package optimizer

import (
	"math"
	"os"
	"testing"

	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/projections"
)

func leagueRules(t *testing.T, name, id string) fantrax.LeagueRules {
	t.Helper()
	b, err := os.ReadFile("../fantrax/testdata/league_rules/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := fantrax.ParseLeagueRules(b, id)
	if err != nil || r.Err() != nil {
		t.Fatal(err, r.Err())
	}
	return r
}

// The points below were worked out by hand from the weights of each league.
// The second league is a fixture: no real second league was available.
//
// Both hitters can only play UT. Power is worth more in the second league, so
// the same two players give a different lineup in each one.
func TestRulesOfALeague_DecideThePointsAndTheLineup(t *testing.T) {
	bat := projections.NewFanGraphsSourceFromEntries([]projections.SourceEntry{
		{Name: "Contact", Team: "NYY", Proj: projections.Projection{G: 100, H: 150, HR: 10, BB: 20, SO: 50}},
		{Name: "Power", Team: "NYY", Proj: projections.Projection{G: 100, H: 90, HR: 35, BB: 60, SO: 190}},
	})
	pit := projections.NewFanGraphsPitcherSourceFromEntries([]projections.PitcherSourceEntry{
		{Name: "Reliever", Team: "NYY", Proj: projections.PitcherProjection{G: 50, IP: 100, K: 110, ER: 40, SV: 30}},
	})
	hitters := []fantrax.Player{
		{ID: "c", Name: "Contact", MLBTeam: "NYY", Positions: []string{"014"}, Status: "Reserve"},
		{ID: "p", Name: "Power", MLBTeam: "NYY", Positions: []string{"014"}, Status: "Reserve"},
	}
	pitchers := []fantrax.Player{{ID: "r", Name: "Reliever", MLBTeam: "NYY", Positions: []string{"016"}, PosShortNames: "RP", Status: "Reserve"}}

	for _, tc := range []struct {
		name, id                 string
		contact, power, reliever float64
		ut                       string
	}{
		// Contact: 140 1B + 10 HR x4 + 20 BB - 50 SO + 10 XBH x2 + 180 TB = 350.
		// Power: 55 + 35x4 + 60 - 190 + 35x2 + (55 + 140) = 330.
		// Reliever: 100x3 + 110 - 40x2 + 30x8 = 570, in 50 games.
		{"original", "lg-original", 3.50, 3.30, 11.40, "c"},
		// Contact: 140x0.5 + 10x6 + 20x0.25 - 50x0.5 = 110.
		// Power: 55x0.5 + 35x6 + 60x0.25 - 190x0.5 = 157.5.
		// Reliever: 100 + 110x2 - 40x1.5 = 260, in 50 games. SV is zero.
		{"second_points", "lg-second", 1.10, 1.575, 5.20, "p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := leagueRules(t, tc.name, tc.id)
			var ut []fantrax.Slot
			for _, s := range r.HitterSlots {
				if s.PosName == "UT" {
					ut = []fantrax.Slot{s}
				}
			}
			h := OptimizeLineup(hitters, map[string]bool{"NYY": true}, bat, r.HitterScoring, ut, nil)
			p := OptimizePitcherLineup(pitchers, map[string]bool{"NYY": true}, nil, pit, r.PitcherScoring, r.PitcherSlots, nil)

			want := map[string]float64{"c": tc.contact, "p": tc.power, "r": tc.reliever}
			got := map[string]float64{}
			for _, s := range h.Scored {
				got[s.Player.ID] = s.ExpectedPts
			}
			for _, s := range p.Scored {
				got[s.Player.ID] = s.ExpectedPts
			}
			for id, w := range want {
				if math.Abs(got[id]-w) > 1e-9 {
					t.Errorf("%s: %v points, want %v", id, got[id], w)
				}
			}
			if len(h.ToActivate) != 1 || h.ToActivate[0].PlayerID != tc.ut {
				t.Errorf("UT = %+v, want %s", h.ToActivate, tc.ut)
			}
		})
	}
}
