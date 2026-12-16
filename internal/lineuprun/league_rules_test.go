package lineuprun

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/config"
	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/projections"
)

// rulesRun does one real run with a bench player who is hurt and one upgrade to
// apply.
func rulesRun(t *testing.T, cfg config.Config, counts fantrax.SlotCounts, rulesErr error) (*fakeLineupClient, string, error) {
	t.Helper()
	today := time.Date(2026, 8, 26, 0, 0, 0, 0, time.UTC)
	ft := &fakeLineupClient{
		hitters: []fantrax.Player{
			{ID: "h1", Name: "Hot Hitter", MLBTeam: "NYY", Positions: []string{"012"}, Status: "Reserve"},
			{ID: "h2", Name: "Cold Bat", MLBTeam: "BOS", Positions: []string{"012"}, Status: "Active", RosterPosition: "014"},
			{ID: "h3", Name: "Hurt Bat", MLBTeam: "BOS", Positions: []string{"012"}, Status: "Reserve", IsInjured: true},
		},
		seasonStart: time.Date(2026, 3, 25, 0, 0, 0, 0, time.UTC),
		seasonEnd:   time.Date(2026, 9, 27, 0, 0, 0, 0, time.UTC),
		period:      155, counts: counts, rulesErr: rulesErr,
	}
	bat := projections.NewFanGraphsSourceFromEntries([]projections.SourceEntry{
		{Name: "Hot Hitter", Team: "NYY", Proj: projections.Projection{G: 100, HR: 30}},
		{Name: "Cold Bat", Team: "BOS", Proj: projections.Projection{G: 100, HR: 5}},
	})
	sched := &fakeDateSchedule{fakeSchedule: fakeSchedule{playing: map[string]map[string]bool{
		today.Format("2006-01-02"): {"NYY": true, "BOS": true}}}}
	cfg.LeagueID, cfg.TeamID, cfg.AutoApply, cfg.Dates = "lg1", "team1", true, []time.Time{today}
	var out bytes.Buffer
	_, err := Run(context.Background(), ft, &cfg, withFakeDeps(Options{Today: today, CheckRoster: true,
		HitterSystem: "depthcharts", PitcherSystem: "depthcharts", Out: &out},
		bat, projections.NewFanGraphsPitcherSourceFromEntries(nil), sched))
	return ft, out.String(), err
}

// A run with rules that were refused, or that are not known, must not set a
// lineup.
func TestRun_WithoutRulesNothingIsApplied(t *testing.T) {
	unsupported := fantrax.LeagueRules{LeagueID: "lg1", Unsupported: []string{"the slot \"MI\" is not known"}}.Err()
	for _, rulesErr := range []error{unsupported, errors.New("no rules")} {
		ft, _, err := rulesRun(t, config.Config{}, fantrax.SlotCounts{}, rulesErr)
		if !errors.Is(err, rulesErr) {
			t.Errorf("err = %v, want it to hold %v", err, rulesErr)
		}
		if len(ft.applies) != 0 {
			t.Errorf("%v: applied %+v", rulesErr, ft.applies)
		}
	}
}

func TestRun_NamesTheCategoriesWithNoProjection(t *testing.T) {
	ft, out, err := rulesRun(t, config.Config{}, fantrax.SlotCounts{}, nil)
	if err != nil || len(ft.applies) != 1 {
		t.Fatalf("err %v, %d applies; want a normal run", err, len(ft.applies))
	}
	if !strings.Contains(out, "Scored but not projected: CYC") {
		t.Errorf("the output does not name CYC:\n%s", out)
	}
}

// The count from the league wins. The environment is used only if the league
// did not give one.
func TestRun_RosterCapacity(t *testing.T) {
	for name, tc := range map[string]struct {
		env       int
		league    *int
		wantAlert bool
	}{
		"league says full, env says room": {env: 9, league: new(3), wantAlert: false},
		"league says room, env says full": {env: 3, league: new(9), wantAlert: true},
		"env only, full":                  {env: 3, wantAlert: false},
		"not known":                       {wantAlert: true},
	} {
		_, out, err := rulesRun(t, config.Config{ILSlots: tc.env}, fantrax.SlotCounts{ILUsed: 3, ILCapacity: tc.league}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out, "Hurt Bat"+strings.Repeat(" ", 17)+" (BOS)"); got != tc.wantAlert {
			t.Errorf("%s: alert = %v, want %v\n%s", name, got, tc.wantAlert, out)
		}
	}
}
