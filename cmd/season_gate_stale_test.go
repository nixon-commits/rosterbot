package cmd

import (
	"strings"
	"testing"
	"time"
)

func rollDay(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// The two real windows read on 2026-12-12: the 2026 league and its renewal.
var (
	league2026 = seasonWindow{Start: rollDay(2026, 3, 25), End: rollDay(2026, 9, 27), Source: "fantrax"}
	league2027 = seasonWindow{Start: rollDay(2027, 3, 24), End: rollDay(2027, 9, 26), Source: "fantrax"}
	mlbOpen27  = rollDay(2027, 3, 25)
)

// staleLeague tells a real off-season from a deployment still pointing at last
// year's Fantrax league. The gate asks it only when today is outside the
// window, so every case below has today outside win.
func TestStaleLeague(t *testing.T) {
	cases := []struct {
		name     string
		win      seasonWindow
		mlbStart time.Time
		today    time.Time
		stale    bool
	}{
		// The off-season this was written in: the 2026 league is the newest
		// season there is, and MLB's 2026 opener is behind it.
		{"2026 league in December 2026", league2026, rollDay(2026, 3, 26), rollDay(2026, 12, 12), false},
		// Renewed and configured: the window is ahead of today.
		{"2027 league in January 2027", league2027, mlbOpen27, rollDay(2027, 1, 15), false},
		{"2027 league in December 2027", league2027, rollDay(2027, 3, 25), rollDay(2027, 12, 1), false},
		// The failure this guards: last year's league once this year's
		// season is due or under way.
		{"2026 league on 2027 opening day", league2026, mlbOpen27, mlbOpen27, true},
		{"2026 league in April 2027", league2026, mlbOpen27, rollDay(2027, 4, 10), true},
		{"2026 league in August 2027", league2026, mlbOpen27, rollDay(2027, 8, 1), true},
		// The opening-day rule: before this year's opener the old league is
		// still a real off-season (the renewal may not exist yet), and the
		// day before the opener is the last quiet day.
		{"2026 league in January 2027", league2026, mlbOpen27, rollDay(2027, 1, 15), false},
		{"2026 league the day before the 2027 opener", league2026, mlbOpen27, mlbOpen27.AddDate(0, 0, -1), false},
		// An unknown opener never makes a league stale.
		{"2026 league, MLB opener unknown", league2026, time.Time{}, rollDay(2027, 4, 10), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stale, reason := staleLeague(tc.win, tc.mlbStart, tc.today)
			if stale != tc.stale {
				t.Fatalf("stale = %v, want %v (reason %q)", stale, tc.stale, reason)
			}
			if stale {
				for _, want := range []string{tc.win.End.Format("2006-01-02"), "FANTRAX_LEAGUE_ID", "FANTRAX_TEAM_ID"} {
					if !strings.Contains(reason, want) {
						t.Errorf("reason should name %q: %q", want, reason)
					}
				}
			} else if reason != "" {
				t.Errorf("not stale, but reason = %q", reason)
			}
		})
	}
}
