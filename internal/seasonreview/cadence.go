package seasonreview

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
)

// readLimit is the most records that the review reads from the ledger or the
// feed. Both stores list the newest records first, so a full read can lose only
// the oldest ones, and the section says so when that happens.
const readLimit = 100_000

// feed is the activity feed in the window.
type feed struct {
	missing   string
	truncated bool
	loss      loss
	records   []lineupapi.Notification
}

// ledger is the run ledger in the window.
type ledger struct {
	missing   string
	truncated bool
	loss      loss
	records   []lineupapi.Run
}

// loss is what is known about stored records that the reader did not return.
// It is for the complete store, because the date of such a record is not known.
type loss struct {
	Unread int
	// Unknown says why the records could not be counted. Then Unread is only a
	// lower limit, and zero does not mean that nothing was lost.
	Unknown string
}

// stored counts the objects under a prefix. The second result says why the
// count is not complete, and is empty when it is. A local store has no lister
// and no check.
func stored(ctx context.Context, l lineupapi.InfraLister, prefix string) (int, string) {
	if l == nil || prefix == "" {
		return 0, ""
	}
	got, err := l.ListPrefix(ctx, prefix)
	if err != nil {
		return 0, fmt.Sprintf("the list of objects could not be read: %v", err)
	}
	if got.Truncated {
		return got.Objects, fmt.Sprintf("the list of objects stopped at %s", num(float64(got.Objects)))
	}
	return got.Objects, ""
}

func lost(want, read int, unknown string) loss {
	return loss{Unread: max(0, want-read), Unknown: unknown}
}

func loadFeed(ctx context.Context, src Sources, from, through time.Time) feed {
	st := src.Notifications
	if st == nil {
		return feed{missing: "no notification store is configured"}
	}
	// The count comes first, so a record that a job writes during the read
	// cannot look like a lost one.
	want, unknown := stored(ctx, src.Lister, src.FeedPrefix)
	all, err := st.List(ctx, readLimit)
	if err != nil {
		return feed{missing: fmt.Sprintf("the notification feed could not be read: %v", err)}
	}
	f := feed{truncated: len(all) >= readLimit, loss: lost(want, len(all), unknown)}
	for _, n := range all {
		if inWindow(utcDay(n.CreatedAt), from, through) {
			f.records = append(f.records, n)
		}
	}
	if len(f.records) == 0 {
		f.missing = "the notification feed has no record in the window"
	}
	return f
}

func loadRuns(ctx context.Context, src Sources, from, through time.Time) ledger {
	st := src.Runs
	if st == nil {
		return ledger{missing: "no run ledger is configured"}
	}
	want, unknown := stored(ctx, src.Lister, src.RunsPrefix)
	all, err := st.List(ctx, readLimit)
	if err != nil {
		return ledger{missing: fmt.Sprintf("the run ledger could not be read: %v", err)}
	}
	l := ledger{truncated: len(all) >= readLimit, loss: lost(want, len(all), unknown)}
	for _, r := range all {
		if inWindow(utcDay(r.StartedAt), from, through) {
			l.records = append(l.records, r)
		}
	}
	if len(l.records) == 0 {
		l.missing = "the run ledger has no record in the window"
	}
	return l
}

// Cadence is section 5: how often the lineup job ran, and how often a run had
// something to say.
type Cadence struct {
	Missing     string
	FeedMissing string
	RunLoss     loss
	FeedLoss    loss

	Regimes []Regime
	// IdleDays is how many days with a lineup run are left out because the
	// team had no matchup.
	IdleDays int
	// EveningRuns is how many of the runs left out started on the evening of a
	// matchup day. The UTC day after the last matchup has them.
	EveningRuns  int
	CalendarNote string

	Gains   *Gains // all pushes in the window
	Last30  *Gains // the 30 days that end on the day of the last push
	NoGain  int    // pushes with no gain in the text, which are failures
	PushesN int
}

// Regime is a set of days on which the hourly job did the same thing.
type Regime struct {
	// Matchup is true when the hourly run decided each remaining day of the
	// week, and false when it decided today only.
	Matchup     bool
	First, Last string
	Days        int
	Runs        int // scheduled hourly runs
	// Pushes is each push of the day, the daily --matchup run's included.
	Pushes int
	// RunsPushed is how many of Runs have a push with their run id. The no-op
	// share comes from this and not from Pushes, which other runs add to.
	RunsPushed int
	Moves      int
	Repeats    int // moves of a player who already moved on that UTC day
}

// Gains is the distribution of the gain that each push reported.
type Gains struct {
	First, Last string
	N           int
	Median      float64
	Min         float64
	Buckets     []GainBucket
	FirstRun    int // pushes in the hour of the first run of the day
	Evening     int // pushes from 00:00 to 03:59 UTC
}

// GainBucket counts pushes with a gain of at least From and under To.
type GainBucket struct {
	Label string
	N     int
}

// The hourly Lineup schedule starts at 14:00 UTC and its evening runs are at
// 00:00 to 03:00 UTC (docs/aws-deployment.md).
const (
	firstRunHour   = "14"
	eveningEndHour = "04"
)

const lineupPushTitle = "Fantrax Lineup"

var (
	gainRe = regexp.MustCompile(`\(([+-]\d+(?:\.\d+)?) pts\)`)
	// moveRe reads a player who entered or left the lineup. A ↔ line moves a
	// player between two active slots, so it is not counted.
	moveRe = regexp.MustCompile(`(?m)^\s*[↑↓]\s+(.+?)\s+→`)
)

// hourlyRun reports whether a ledger row is a scheduled lineup run that could
// have changed a lineup.
func hourlyRun(r lineupapi.Run) bool {
	return r.Trigger == "schedule" && strings.HasPrefix(r.Command, "optimize") &&
		!strings.Contains(r.Command, "--dry-run") && r.Outcome != outcomeOffSeason
}

const outcomeOffSeason = "off_season"

func buildCadence(l ledger, f feed, s season, teamID string) Cadence {
	c := Cadence{Missing: l.missing, FeedMissing: f.missing, RunLoss: l.loss, FeedLoss: f.loss}
	if c.Missing != "" {
		return c
	}
	if s.err != nil {
		c.CalendarNote = "The season calendar is not available, so days on which the team had no matchup are included."
	}

	runsByDay := map[string][]lineupapi.Run{}
	for _, r := range l.records {
		if hourlyRun(r) {
			runsByDay[utcDay(r.StartedAt)] = append(runsByDay[utcDay(r.StartedAt)], r)
		}
	}
	pushesByDay := map[string][]lineupapi.Notification{}
	for _, n := range f.records {
		if n.Kind == "lineup" && n.Title == lineupPushTitle {
			pushesByDay[utcDay(n.CreatedAt)] = append(pushesByDay[utcDay(n.CreatedAt)], n)
		}
	}

	hourly, today := &Regime{Matchup: true}, &Regime{}
	for _, d := range sortedKeys(runsByDay) {
		if !s.scoringDay(teamID, d) {
			c.IdleDays++
			for _, r := range runsByDay[d] {
				if s.scoringDay(teamID, leagueDay(r.StartedAt)) {
					c.EveningRuns++
				}
			}
			continue
		}
		// One today-only run puts the day in the second regime. From then on
		// the --matchup run is the daily job, so it is not an hourly run.
		var todayOnly []lineupapi.Run
		for _, r := range runsByDay[d] {
			if !strings.Contains(r.Command, "--matchup") {
				todayOnly = append(todayOnly, r)
			}
		}
		if len(todayOnly) > 0 {
			today.add(d, todayOnly, pushesByDay[d])
		} else {
			hourly.add(d, runsByDay[d], pushesByDay[d])
		}
	}
	for _, r := range []*Regime{hourly, today} {
		if r.Days > 0 {
			c.Regimes = append(c.Regimes, *r)
		}
	}
	if len(c.Regimes) == 0 {
		c.Missing = "the run ledger has no scheduled lineup run on a day with a matchup"
		return c
	}

	var gains []pushGain
	for _, d := range sortedKeys(pushesByDay) {
		for _, n := range pushesByDay[d] {
			c.PushesN++
			m := gainRe.FindStringSubmatch(n.Message)
			if m == nil {
				c.NoGain++
				continue
			}
			v, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				c.NoGain++
				continue
			}
			gains = append(gains, pushGain{at: n.CreatedAt, pts: v})
		}
	}
	c.Gains = summarizeGains(gains)
	if c.Gains != nil {
		last, err := time.Parse("2006-01-02", c.Gains.Last)
		if err == nil {
			start := day(last.AddDate(0, 0, -29))
			var recent []pushGain
			for _, g := range gains {
				if utcDay(g.at) >= start {
					recent = append(recent, g)
				}
			}
			c.Last30 = summarizeGains(recent)
		}
	}
	return c
}

func (r *Regime) add(d string, runs []lineupapi.Run, pushes []lineupapi.Notification) {
	if r.First == "" {
		r.First = d
	}
	r.Last = d
	r.Days++
	r.Runs += len(runs)
	r.Pushes += len(pushes)
	pushed := map[string]bool{}
	seen := map[string]bool{}
	for _, n := range pushes {
		pushed[n.RunID] = true
		for _, m := range moveRe.FindAllStringSubmatch(n.Message, -1) {
			r.Moves++
			if seen[m[1]] {
				r.Repeats++
			}
			seen[m[1]] = true
		}
	}
	for _, run := range runs {
		if run.ID != "" && pushed[run.ID] {
			r.RunsPushed++
		}
	}
}

type pushGain struct {
	at  string
	pts float64
}

func summarizeGains(gs []pushGain) *Gains {
	if len(gs) == 0 {
		return nil
	}
	sort.SliceStable(gs, func(i, j int) bool { return gs[i].at < gs[j].at })
	out := &Gains{First: utcDay(gs[0].at), Last: utcDay(gs[len(gs)-1].at), N: len(gs), Min: gs[0].pts}
	bounds := []struct {
		label string
		under float64
	}{{"under 1", 1}, {"1 to 2", 2}, {"2 to 5", 5}, {"5 to 10", 10}}
	out.Buckets = make([]GainBucket, len(bounds)+1)
	for i, b := range bounds {
		out.Buckets[i].Label = b.label
	}
	out.Buckets[len(bounds)].Label = "10 or more"
	pts := make([]float64, 0, len(gs))
	for _, g := range gs {
		pts = append(pts, g.pts)
		out.Min = min(out.Min, g.pts)
		i := 0
		for i < len(bounds) && g.pts >= bounds[i].under {
			i++
		}
		out.Buckets[i].N++
		if len(g.at) >= 13 {
			switch h := g.at[11:13]; {
			case h == firstRunHour:
				out.FirstRun++
			case h < eveningEndHour:
				out.Evening++
			}
		}
	}
	out.Median = median(pts)
	return out
}
