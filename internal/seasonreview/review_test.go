package seasonreview

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/analysis"
	"github.com/nixon-commits/rosterbot/internal/backtest"
	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/lineupgap"
	"github.com/pmurley/go-fantrax/auth_client"
)

var update = flag.Bool("update", false, "rewrite the golden file")

func d(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

// fakeLeague is a league of four teams with two regular-season weeks and one
// playoff round, in which only teams a and b are paired. Each team has one
// hitter slot, one player in it and one player on the bench, so its efficiency
// is fixed by the two point values.
type fakeLeague struct {
	season    int
	slots     []fantrax.Slot
	failTeam  string
	failStart time.Time // failTeam fails only for the week from this day; zero means each week
	noPoints  bool      // the first bench row of team b has no game log
	periodErr error
}

var lineup = map[string][2]float64{"a": {8, 10}, "b": {5, 10}, "c": {9, 10}, "d": {6, 10}}

func newLeague() *fakeLeague {
	return &fakeLeague{season: 2026, slots: []fantrax.Slot{{PosID: "014", PosName: "UT"}}}
}

func (f *fakeLeague) GetSeasonDateRange() (time.Time, time.Time, error) {
	return time.Date(f.season, 7, 6, 0, 0, 0, 0, time.UTC), time.Date(f.season, 7, 26, 0, 0, 0, 0, time.UTC), nil
}

func (f *fakeLeague) GetScoringPeriodsAndTeams() ([]fantrax.ScoringPeriod, map[string]string, map[string]string, error) {
	return []fantrax.ScoringPeriod{
		{Number: 1, StartDate: d("2026-07-06"), EndDate: d("2026-07-12")},
		{Number: 2, StartDate: d("2026-07-13"), EndDate: d("2026-07-19")},
		{Number: 3, StartDate: d("2026-07-20"), EndDate: d("2026-07-26"), Playoff: true},
	}, map[string]string{"a": "Alpha", "b": "Beta | Co", "c": "Gamma", "d": "Delta"}, nil, f.periodErr
}

func (f *fakeLeague) GetPlayoffBracket() (*auth_client.PlayoffBracket, error) {
	team := func(id, name string) auth_client.PlayoffSlot {
		return auth_client.PlayoffSlot{Kind: auth_client.PlayoffSlotTeam, TeamID: id, TeamName: name}
	}
	return &auth_client.PlayoffBracket{Rounds: []auth_client.PlayoffRound{{
		Number: 1, ScoringPeriod: 3, StartDate: d("2026-07-20"), EndDate: d("2026-07-26"),
		Matchups: []auth_client.PlayoffMatchup{
			{Home: team("b", "Beta | Co"), Away: team("a", "Alpha"), HomeScore: 35, AwayScore: 56, Scored: true},
			{Home: team("c", "Gamma"), Away: auth_client.PlayoffSlot{Kind: auth_client.PlayoffSlotBye}},
		},
	}}}, nil
}

func (f *fakeLeague) GetActiveSlots() ([]fantrax.Slot, error) { return f.slots, nil }
func (f *fakeLeague) GetPitcherSlots() ([]fantrax.Slot, error) {
	return []fantrax.Slot{{PosID: "017", PosName: "P"}}, nil
}
func (f *fakeLeague) GetScoringWeights() (fantrax.ScoringWeights, error) {
	return fantrax.ScoringWeights{"HR": 4}, nil
}
func (f *fakeLeague) GetPitcherScoringWeights() (fantrax.ScoringWeights, error) {
	return fantrax.ScoringWeights{"K": 1}, nil
}

func (f *fakeLeague) DailyFantasyPoints(teamID string, start, end, _ time.Time, _ string, _ time.Duration) ([]fantrax.DayRoster, error) {
	if teamID == f.failTeam && (f.failStart.IsZero() || f.failStart.Equal(start)) {
		return nil, errors.New("snapshot absent")
	}
	var out []fantrax.DayRoster
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		pts := lineup[teamID]
		out = append(out, fantrax.DayRoster{Date: day, Players: []fantrax.DayPlayerFP{
			{PlayerID: teamID + "1", Name: "Active", SlotPosID: "014", StatusID: "1", Active: true, HadGame: true, FPts: pts[0], Positions: []string{"014"}},
			{PlayerID: teamID + "2", Name: "Bench", StatusID: "2", HadGame: true, FPts: pts[1], Positions: []string{"014"},
				PointsMissing: f.noPoints && teamID == "b" && day.Equal(d("2026-07-07"))},
		}})
	}
	return out, nil
}

type fakeRuns []lineupapi.Run

func (r fakeRuns) List(context.Context, int) ([]lineupapi.Run, error) { return r, nil }

type fakeLister map[string]int

func (l fakeLister) ListPrefix(_ context.Context, prefix string) (lineupapi.PrefixListing, error) {
	return lineupapi.PrefixListing{Objects: l[prefix]}, nil
}

// brokenLister gives one fixed answer.
type brokenLister struct {
	got lineupapi.PrefixListing
	err error
}

func (l brokenLister) ListPrefix(context.Context, string) (lineupapi.PrefixListing, error) {
	return l.got, l.err
}

// brokenSnapshots fails on one key.
type brokenSnapshots struct {
	Snapshots
	key string
}

func (s brokenSnapshots) Get(key string) ([]byte, bool, error) {
	if key == s.key {
		return nil, false, errors.New("connection reset")
	}
	return s.Snapshots.Get(key)
}

func rendered(t *testing.T, r Review) string {
	t.Helper()
	var b strings.Builder
	must(t, Render(&b, r))
	return b.String()
}

// must fails the test on a fixture that could not be written.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fixture fills file stores under a temporary directory and returns them.
func fixture(t *testing.T) (Sources, string) {
	t.Helper()
	root := t.TempDir()
	src := Sources{League: newLeague(), SnapshotDir: "snapshots"}

	// Grades: "good" ranks perfectly on three days, "bad" is reversed on one.
	gradeDir := filepath.Join(root, "grades")
	gw := analysis.NewFileWriter(gradeDir)
	for i, dt := range []string{"2026-07-06", "2026-07-07", "2026-07-08"} {
		rows := func(sys string, proj [4]float64) []analysis.GradeRow {
			var out []analysis.GradeRow
			for j, act := range []float64{1, 2, 3, 4} {
				out = append(out, analysis.GradeRow{Dt: dt, System: sys, PlayerID: fmt.Sprint(j),
					Projected: proj[j], Actual: act, IsPitcher: j == 3})
			}
			return out
		}
		must(t, gw.WriteGrades(d(dt), "good", rows("good", [4]float64{2, 3, 4, 5})))
		bad := [4]float64{1, 2, 3, 4}
		if i == 0 {
			bad = [4]float64{4, 3, 2, 1}
		}
		must(t, gw.WriteGrades(d(dt), "bad", rows("bad", bad)))
	}
	src.Grades = analysis.NewFileReader(gradeDir)

	gapDir := filepath.Join(root, "gaps")
	must(t, lineupgap.NewFileWriter(gapDir).WriteGaps(d("2026-07-06"), []lineupgap.Row{{Dt: "2026-07-06", ActualPts: 8, OptimalPts: 10, Gap: -2}}))
	src.Gaps = lineupgap.NewFileReader(gapDir)

	snaps := backtest.NewFileSnapshotStore(filepath.Join(root, "backtest"))
	for _, dt := range []string{"2026-07-06", "2026-07-07"} {
		must(t, backtest.WriteSnapshot(snaps, "snapshots", backtest.Snapshot{
			Date: dt, GeneratedAt: d(dt).Add(18 * time.Hour),
			Pitchers: []backtest.SnapshotPlayer{
				{PlayerID: "p1", IsPitcher: true, IsStarter: true, HasGame: true, Role: "SP", Status: "Active", ProjPtsPerGame: 10, Eligibility: []string{"015"}},
				{PlayerID: "p2", IsPitcher: true, GSSuppressed: true, HasGame: true, Role: "SP", Status: "Reserve", ProjPtsPerGame: 6, Eligibility: []string{"015"}},
			},
		}))
	}
	src.Snapshots = snaps

	// Runs: one hourly --matchup day, one today-only day, one day after team a
	// could still play, and rows that the cadence must not count.
	run := func(id, at, cmd, status string) lineupapi.Run {
		return lineupapi.Run{ID: id, StartedAt: at, Command: cmd, Status: status, Trigger: "schedule"}
	}
	src.Runs = fakeRuns{
		run("r1", "2026-07-06T14:00:00Z", "optimize --matchup", "SUCCESS"),
		run("r2", "2026-07-06T15:00:00Z", "optimize --matchup", "SUCCESS"),
		run("r3", "2026-07-07T13:45:00Z", "optimize --matchup", "SUCCESS"),
		run("r4", "2026-07-07T14:00:00Z", "optimize", "SUCCESS"),
		run("r5", "2026-07-07T15:00:00Z", "optimize", "SUCCESS"),
		run("r6", "2026-07-07T16:00:00Z", "optimize", "SUCCESS"),
		run("r7", "2026-07-07T17:00:00Z", "optimize", "FAILED"),
		run("r8", "2026-07-07T18:00:00Z", "optimize --dry-run", "SUCCESS"),
		run("r9", "2026-07-08T12:00:00Z", "waivers", "FAILED"),
		run("r0", "2025-07-08T12:00:00Z", "waivers", "FAILED"), // another season
	}

	feedDir := filepath.Join(root, "feed")
	fw := lineupapi.NewFileNotificationStore(feedDir)
	put := func(id, at, kind, title, msg, runID string) {
		must(t, fw.PutNotification(context.Background(), lineupapi.Notification{ID: id, CreatedAt: at, Kind: kind, Title: title, Message: msg, RunID: runID}))
	}
	put("n1", "2026-07-06T14:01:00Z", "lineup", "Fantrax Lineup", "Mon Jul 6: 1 hitter change (+0.50 pts)\n  ↑ Ann → OF\n  ↓ Bob → BN", "r1")
	put("n2", "2026-07-06T15:01:00Z", "lineup", "Fantrax Lineup", "Mon Jul 6: 1 hitter change (+3.50 pts)\n  ↑ Bob → OF\n  ↔ Cal → UT", "r2")
	put("n3", "2026-07-07T14:01:00Z", "lineup", "Fantrax Lineup", "Tue Jul 7: 1 hitter change (+12.00 pts)\n  ↑ Dee → OF", "r4")
	put("n4", "2026-07-07T15:01:00Z", "lineup", "Fantrax Lineup", "apply failed", "r5")
	put("n5", "2026-07-07T16:01:00Z", "lineup", "GS Floor Risk", "minimum at risk", "r6")
	put("n6", "2026-07-08T16:01:00Z", "alert", "⚠️ Stale cache", "old", "")
	src.Notifications = fw

	src.Lister = fakeLister{"opsalert/task/": 2, "opsalert/heartbeat/": 1}
	return src, root
}

func options() Options {
	return Options{Season: 2026, TeamID: "a", Now: d("2026-07-30").Add(12 * time.Hour)}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestBuild_Efficiency(t *testing.T) {
	src, _ := fixture(t)
	e := Build(context.Background(), src, options()).Efficiency
	if e.Missing != "" {
		t.Fatalf("efficiency is missing: %s", e.Missing)
	}
	if e.Weeks != 2 || e.TeamWeeks != 8 || e.Expected != 8 {
		t.Errorf("weeks %d, team-weeks %d of %d, want 2, 8 of 8", e.Weeks, e.TeamWeeks, e.Expected)
	}
	var order []string
	for _, l := range e.Regular {
		order = append(order, l.TeamID)
	}
	if got := strings.Join(order, ""); got != "cadb" {
		t.Errorf("rank order = %q, want cadb", got)
	}
	if !near(e.Pooled, 0.70) || !near(e.Median, 0.70) {
		t.Errorf("pooled %v, median %v, want 0.70 and 0.70", e.Pooled, e.Median)
	}
	// The bye team is not paired, so it plays no third week and is not in the
	// full-season table.
	if len(e.Full) != 2 || e.Full[0].TeamID != "a" || e.Full[0].Weeks != 3 {
		t.Errorf("full season = %+v, want teams a and b with 3 weeks", e.Full)
	}
	// The home team lost, so the result must not follow the slot order.
	if len(e.Rounds) != 1 || e.Rounds[0].Winner.TeamID != "a" || e.Rounds[0].Loser.TeamID != "b" {
		t.Errorf("rounds = %+v, want a over b", e.Rounds)
	}
}

func TestBuild_ThroughCutsWeeks(t *testing.T) {
	src, _ := fixture(t)
	o := options()
	o.Through = d("2026-07-18") // one day before week 2 ends
	r := Build(context.Background(), src, o)
	if r.Efficiency.Weeks != 1 || len(r.Efficiency.Rounds) != 0 {
		t.Errorf("weeks = %d, rounds = %d, want 1 and 0", r.Efficiency.Weeks, len(r.Efficiency.Rounds))
	}
}

// A team-week that cannot be read is named. It is not a week of zero points.
func TestBuild_UnreadTeamWeekIsNamed(t *testing.T) {
	src, _ := fixture(t)
	lg := newLeague()
	lg.failTeam = "c"
	src.League = lg
	e := Build(context.Background(), src, options()).Efficiency
	if e.TeamWeeks != 6 || e.Expected != 8 || len(e.Errors) != 2 {
		t.Errorf("team-weeks %d of %d with %d errors, want 6 of 8 with 2", e.TeamWeeks, e.Expected, len(e.Errors))
	}
	for _, l := range e.Regular {
		if l.TeamID == "c" {
			t.Errorf("team c is in the table: %+v", l)
		}
	}
}

// The bracket decides what is a result. A team-week that cannot be read must not
// remove the round, or the document says that there was no decided round.
func TestBuild_UnreadPlayoffWeekKeepsTheRound(t *testing.T) {
	src, _ := fixture(t)
	lg := newLeague()
	lg.failTeam, lg.failStart = "a", d("2026-07-20")
	src.League = lg
	r := Build(context.Background(), src, options())
	e := r.Efficiency
	if len(e.Rounds) != 1 || !e.Rounds[0].WinnerUnread || e.Rounds[0].LoserUnread || e.Rounds[0].Winner.ActualPts != 56 {
		t.Fatalf("rounds = %+v, want a as an unread winner with the bracket score", e.Rounds)
	}
	if len(e.Full) != 2 {
		t.Errorf("full season = %+v, want both teams of the round", e.Full)
	}
	if doc := rendered(t, r); !strings.Contains(doc, "Alpha 56, Beta \\| Co 35 | not read | 50.0%") {
		t.Errorf("the document does not show the round:\n%s", doc)
	}
}

// A game log that cannot be read leaves a zero in the total. The document must
// say so, because the table does not show it.
func TestBuild_MissingPointsAreReported(t *testing.T) {
	src, _ := fixture(t)
	lg := newLeague()
	lg.noPoints = true
	src.League = lg
	if doc := rendered(t, Build(context.Background(), src, options())); !strings.Contains(doc, "**1 player-day(s) count as zero points**") ||
		!strings.Contains(doc, "2026-07-07, Beta | Co, Bench") {
		t.Errorf("the document does not report the missing points:\n%s", doc)
	}
}

// An empty slot list comes back with no error when the public league API is
// closed. It must stop the section, because each optimal lineup is then zero.
func TestBuild_LeagueDataThatCannotBeUsed(t *testing.T) {
	for _, tc := range []struct {
		name string
		lg   League
		want string
	}{
		{"no slots", &fakeLeague{season: 2026}, "0 hitter"},
		{"wrong season", &fakeLeague{season: 2027, slots: newLeague().slots}, "for 2027, not 2026"},
		{"read error", &fakeLeague{season: 2026, slots: newLeague().slots, periodErr: fantrax.ErrNotStored}, "not in the stored Fantrax data"},
		{"no source", nil, "no Fantrax data source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, _ := fixture(t)
			src.League = tc.lg
			r := Build(context.Background(), src, options())
			if !strings.Contains(r.Efficiency.Missing, tc.want) {
				t.Errorf("Missing = %q, want it to contain %q", r.Efficiency.Missing, tc.want)
			}
			if r.Projections.Missing != "" || r.Cadence.Missing != "" {
				t.Error("the failure of section 1 stopped a different section")
			}
		})
	}
}

// With a team that is not in the league, each playoff day would look like a day
// with no matchup.
func TestBuild_TeamOfADifferentLeague(t *testing.T) {
	for _, id := range []string{"", "z"} {
		src, _ := fixture(t)
		o := options()
		o.TeamID = id
		r := Build(context.Background(), src, o)
		if !strings.Contains(r.Efficiency.Missing, "FANTRAX_TEAM_ID") || r.Cadence.CalendarNote == "" || r.Cadence.IdleDays != 0 {
			t.Errorf("team %q: missing = %q, idle days = %d", id, r.Efficiency.Missing, r.Cadence.IdleDays)
		}
	}
}

func TestBuild_Projections(t *testing.T) {
	src, _ := fixture(t)
	p := Build(context.Background(), src, options()).Projections
	if len(p.Systems) != 2 || p.Systems[0].System != "good" {
		t.Fatalf("systems = %+v, want good first", p.Systems)
	}
	if g := p.Systems[0]; !near(g.Rho, 1) || g.Days != 3 || g.Graded != 3 || g.PlayerDays != 12 || !near(g.MAE, 1) || !near(g.HitterBias.V, 1) {
		t.Errorf("good = %+v", g)
	}
	if b := p.Systems[1]; !near(b.Rho, 1.0/3) {
		t.Errorf("rho of bad = %v, want 1/3", b.Rho)
	}
	// One pitcher in a day cannot be ranked, and that is no data, not zero.
	if p.Systems[0].PitcherRho.N != 0 {
		t.Errorf("pitcher rho = %+v, want no days", p.Systems[0].PitcherRho)
	}
	if len(p.Pairs) != 1 {
		t.Fatalf("pairs = %+v, want one", p.Pairs)
	}
	if x := p.Pairs[0]; x.Days != 3 || x.ABetter != 1 || !near(x.MeanDelta, 2.0/3) || !near(x.SD, 2/math.Sqrt(3)) {
		t.Errorf("pair = %+v", x)
	}
}

// The pairs must not mix stale captures in without a word.
func TestBuild_PairsWithoutWithheldCaptures(t *testing.T) {
	src, _ := fixture(t)
	dir := t.TempDir()
	w := analysis.NewFileWriter(dir)
	x := analysis.Exclusions()[0]
	clean := d(x.Dt).AddDate(0, 0, -20)
	for _, day := range []time.Time{d(x.Dt), clean} {
		for _, sys := range []string{x.System, "other"} {
			var rows []analysis.GradeRow
			for j := range 4 {
				rows = append(rows, analysis.GradeRow{Dt: day.Format("2006-01-02"), System: sys, PlayerID: fmt.Sprint(j), Projected: float64(j), Actual: float64(j)})
			}
			must(t, w.WriteGrades(day, sys, rows))
		}
	}
	src.Grades = analysis.NewFileReader(dir)
	o := options()
	o.Through = d(x.Dt)
	r := Build(context.Background(), src, o)
	p := r.Projections
	if len(p.Pairs) != 1 || p.Pairs[0].Days != 2 || len(p.WithheldPairs) != 1 || p.WithheldPairs[0].Days != 1 {
		t.Fatalf("pairs = %+v, without the stale day = %+v, want 2 days and 1", p.Pairs, p.WithheldPairs)
	}
	if !strings.Contains(rendered(t, r), "This table includes the withheld captures too") {
		t.Error("the document does not say that the pairs include stale captures")
	}
}

func TestBuild_GateAndAlerts(t *testing.T) {
	src, _ := fixture(t)
	g := Build(context.Background(), src, options()).Gate
	if g.Missing != "" || g.Summary.DaysWithSnapshot != 2 || g.Summary.Days != 21 {
		t.Fatalf("gate = %+v", g)
	}
	if g.Summary.StarterDays != 4 || g.Summary.SuppressedStarts != 2 {
		t.Errorf("starter days %d, suppressed %d, want 4 and 2", g.Summary.StarterDays, g.Summary.SuppressedStarts)
	}
	if len(g.FloorAlerts) != 1 || len(g.ILAlerts) != 0 {
		t.Errorf("alerts = %v and %v, want one floor alert", g.FloorAlerts, g.ILAlerts)
	}
}

// backtest.LoadSnapshot reads a failed read as an absent day.
func TestBuild_UnreadSnapshotIsNotAnAbsentOne(t *testing.T) {
	src, _ := fixture(t)
	src.Snapshots = brokenSnapshots{src.Snapshots, "snapshots/2026-07-07.json"}
	r := Build(context.Background(), src, options())
	if r.Gate.Unread != 1 || r.Gate.Summary.DaysWithSnapshot != 1 {
		t.Errorf("unread %d, read %d, want 1 and 1", r.Gate.Unread, r.Gate.Summary.DaysWithSnapshot)
	}
	if !strings.Contains(rendered(t, r), "**1 snapshot(s) could not be read**") {
		t.Error("the document does not report the failed read")
	}
}

func TestBuild_Cadence(t *testing.T) {
	src, _ := fixture(t)
	c := Build(context.Background(), src, options()).Cadence
	if len(c.Regimes) != 2 {
		t.Fatalf("regimes = %+v, want two", c.Regimes)
	}
	want := []Regime{
		// Ann and Bob, then Bob again. The ↔ line is a slot change, not a move.
		{Matchup: true, First: "2026-07-06", Last: "2026-07-06", Days: 1, Runs: 2, Pushes: 2, RunsPushed: 2, Moves: 3, Repeats: 1},
		// The --matchup run and the dry run of the second day are not hourly runs.
		{First: "2026-07-07", Last: "2026-07-07", Days: 1, Runs: 4, Pushes: 2, RunsPushed: 2, Moves: 1},
	}
	for i := range want {
		if c.Regimes[i] != want[i] {
			t.Errorf("regime %d = %+v\nwant %+v", i, c.Regimes[i], want[i])
		}
	}
	if c.Gains == nil || c.Gains.N != 3 || !near(c.Gains.Median, 3.5) || c.NoGain != 1 || c.Gains.FirstRun != 2 {
		t.Errorf("gains = %+v, no gain %d", c.Gains, c.NoGain)
	}
}

// After an elimination the job still runs and has nothing to do. Those days
// would make the no-op share look worse than it is.
func TestBuild_CadenceLeavesOutIdleDays(t *testing.T) {
	src, _ := fixture(t)
	src.Runs = fakeRuns{
		{ID: "x1", StartedAt: "2026-07-07T14:00:00Z", Command: "optimize", Trigger: "schedule"},
		{ID: "x2", StartedAt: "2026-07-21T14:00:00Z", Command: "optimize", Trigger: "schedule"},
	}
	o := options()
	o.TeamID = "d" // not in the bracket
	c := Build(context.Background(), src, o).Cadence
	if c.IdleDays != 1 || len(c.Regimes) != 1 || c.Regimes[0].Days != 1 {
		t.Errorf("idle %d, regimes %+v, want one idle day and one counted day", c.IdleDays, c.Regimes)
	}
}

// The runs from 00:00 UTC belong to the evening of the last matchup day. They
// are left out, and the document must not call them runs with no matchup.
func TestBuild_LastEveningIsNamed(t *testing.T) {
	src, _ := fixture(t)
	src.Runs = fakeRuns{
		{ID: "x1", StartedAt: "2026-07-19T23:00:00Z", Command: "optimize", Trigger: "schedule"},
		{ID: "x2", StartedAt: "2026-07-20T02:00:00Z", Command: "optimize", Trigger: "schedule"},
		{ID: "x3", StartedAt: "2026-07-20T14:00:00Z", Command: "optimize", Trigger: "schedule"},
	}
	o := options()
	o.TeamID = "d" // eliminated after week 2
	r := Build(context.Background(), src, o)
	if r.Cadence.IdleDays != 1 || r.Cadence.EveningRuns != 1 {
		t.Errorf("idle days %d, evening runs %d, want 1 and 1", r.Cadence.IdleDays, r.Cadence.EveningRuns)
	}
	if !strings.Contains(rendered(t, r), "1 of the runs left out started on the evening") {
		t.Error("the document does not name the evening run")
	}
}

// The daily --matchup run sends pushes but is not an hourly run. Its pushes must
// not lower the no-op share of the hourly runs.
func TestBuild_NoOpShareIsForTheCountedRuns(t *testing.T) {
	src, _ := fixture(t)
	for i := range 5 {
		must(t, src.Notifications.(*lineupapi.FileNotificationStore).PutNotification(context.Background(), lineupapi.Notification{
			ID: fmt.Sprintf("m%d", i), CreatedAt: "2026-07-07T13:46:00Z", Kind: "lineup", Title: "Fantrax Lineup", Message: "(+3.00 pts)", RunID: "r3"}))
	}
	r := Build(context.Background(), src, options())
	if got := r.Cadence.Regimes[1]; got.Runs != 4 || got.RunsPushed != 2 || got.Pushes != 7 {
		t.Fatalf("regime = %+v", got)
	}
	if doc := rendered(t, r); !strings.Contains(doc, "| 1 | 4.0 | 7.0 | 50% |") {
		t.Errorf("want 2 of 4 hourly runs with no push:\n%s", doc)
	}
}

func TestBuild_Operations(t *testing.T) {
	src, _ := fixture(t)
	o := Build(context.Background(), src, options()).Operations
	if o.Runs != 9 || o.Failed != 2 || o.Notifications != 6 || o.StaleCache != 1 {
		t.Errorf("runs %d, failed %d, notifications %d, stale %d, want 9, 2, 6, 1", o.Runs, o.Failed, o.Notifications, o.StaleCache)
	}
	if o.MarkersMissing != "" || len(o.Markers) != 4 || o.Markers[0].N != 2 {
		t.Errorf("markers = %+v (%s)", o.Markers, o.MarkersMissing)
	}
}

// The readers of the ledger and the feed drop an object that they cannot read,
// with no error. Seen on 2026-12-15: a bad connection lost 8 of 2,702 runs.
func TestBuild_UnreadRecordsAreReported(t *testing.T) {
	src, _ := fixture(t)
	src.RunsPrefix, src.FeedPrefix = "runledger/user=u/", "notifications/user=u/"
	src.Lister = fakeLister{src.RunsPrefix: 13, src.FeedPrefix: 6} // 10 runs and 6 records are read
	r := Build(context.Background(), src, options())
	if r.Operations.RunLoss.Unread != 3 || r.Cadence.RunLoss.Unread != 3 || r.Operations.FeedLoss != (loss{}) {
		t.Errorf("runs %+v and %+v, feed %+v, want 3, 3 and none", r.Operations.RunLoss, r.Cadence.RunLoss, r.Operations.FeedLoss)
	}
	if n := strings.Count(rendered(t, r), "**3 stored run record(s) could not be read**"); n != 2 {
		t.Errorf("the document reports the loss %d times, want it in sections 5 and 6", n)
	}
}

// A check that could not be made must not look like a check that found nothing.
func TestBuild_LossCheckThatCannotBeMade(t *testing.T) {
	for want, l := range map[string]brokenLister{
		"could not be read: no route": {err: errors.New("no route")},
		"stopped at 20,000":           {got: lineupapi.PrefixListing{Objects: 20000, Truncated: true}},
	} {
		src, _ := fixture(t)
		src.RunsPrefix, src.FeedPrefix, src.Lister = "runledger/", "notifications/", l
		doc := rendered(t, Build(context.Background(), src, options()))
		if strings.Count(doc, want) < 4 || strings.Count(doc, "**The check for lost run records is not complete:**") != 2 {
			t.Errorf("the document does not say %q in sections 5 and 6:\n%s", want, doc)
		}
	}
}

// A marker lives for 30 days. A review in December must not report the markers
// of December as the season's pages.
func TestBuild_ExpiredMarkersAreNotCounted(t *testing.T) {
	src, _ := fixture(t)
	o := options()
	o.Now = d("2026-12-15")
	got := Build(context.Background(), src, o).Operations
	if got.MarkersMissing == "" || got.Markers != nil {
		t.Errorf("markers = %+v, want them absent with a reason", got.Markers)
	}
}

func TestRender_Golden(t *testing.T) {
	src, _ := fixture(t)
	o := options()
	o.CaptureSplit = d("2026-07-07")
	var b strings.Builder
	must(t, Render(&b, Build(context.Background(), src, o)))
	golden := filepath.Join("testdata", "review.golden.md")
	if *update {
		must(t, os.MkdirAll("testdata", 0o755))
		must(t, os.WriteFile(golden, []byte(b.String()), 0o644))
	}
	want, err := os.ReadFile(golden)
	must(t, err)
	if b.String() != string(want) {
		t.Errorf("the document differs from %s. Run with -update and read the diff.\n%s", golden, b.String())
	}
}

// With no data each section stays, with its heading and the reason. No part of
// the document may print a zero or a NaN as a result.
func TestRender_AbsentDataIsNotZero(t *testing.T) {
	empty := t.TempDir()
	for name, src := range map[string]Sources{
		"no stores": {},
		"empty stores": {
			Grades: analysis.NewFileReader(empty), Gaps: lineupgap.NewFileReader(empty),
			Snapshots: backtest.NewFileSnapshotStore(empty), SnapshotDir: "snapshots",
			Runs: fakeRuns{}, Notifications: lineupapi.NewFileNotificationStore(empty),
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := Build(context.Background(), src, options())
			if !r.Empty() {
				t.Error("Empty() = false for a review with no data")
			}
			var b strings.Builder
			must(t, Render(&b, r))
			doc := b.String()
			for i := 1; i <= 6; i++ {
				if !strings.Contains(doc, fmt.Sprintf("\n## %d. ", i)) {
					t.Errorf("section %d is absent", i)
				}
			}
			for _, bad := range []string{"NaN", "Inf", "**0", "0.0%", "| 0 |", "0 of 0"} {
				if strings.Contains(doc, bad) {
					t.Errorf("the document prints %q for absent data:\n%s", bad, doc)
				}
			}
			if n := strings.Count(doc, ": no data.**"); n < 7 {
				t.Errorf("%d parts say that they have no data, want at least 7:\n%s", n, doc)
			}
		})
	}
}

// The review must not change the stores that it reads.
func TestBuild_LeavesTheStoresUnchanged(t *testing.T) {
	src, root := fixture(t)
	state := func() string {
		var b strings.Builder
		must(t, filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			raw, err := os.ReadFile(p)
			fmt.Fprintf(&b, "%s %x\n", p, raw)
			return err
		}))
		return b.String()
	}
	before := state()
	Build(context.Background(), src, options())
	if after := state(); after != before {
		t.Error("a store file changed during the review")
	}
	if err := newSnapshotReader(src.Snapshots).Put("x", nil); err == nil {
		t.Error("the snapshot store accepted a write")
	}
}
