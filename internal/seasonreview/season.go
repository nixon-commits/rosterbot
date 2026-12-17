package seasonreview

import (
	"errors"
	"fmt"
	"time"

	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/pmurley/go-fantrax/auth_client"
)

var errReadOnly = errors.New("season review: the stores are read-only")

// season is the league calendar and configuration. err is set when any part of
// it is absent, and then no other field is used.
type season struct {
	start, end   time.Time
	periods      []fantrax.ScoringPeriod
	teams        map[string]string
	bracket      *auth_client.PlayoffBracket
	hitterSlots  []fantrax.Slot
	pitcherSlots []fantrax.Slot
	err          error
}

func loadSeason(lg League, year int, teamID string) season {
	if lg == nil {
		return season{err: errors.New("no Fantrax data source is configured")}
	}
	var s season
	fail := func(what string, err error) season { return season{err: fmt.Errorf("%s: %w", what, err)} }

	var err error
	if s.start, s.end, err = lg.GetSeasonDateRange(); err != nil {
		return fail("season dates", err)
	}
	if s.start.Year() != year {
		// A renewed league has a new ID. After a year rollover the configured
		// league is the new one, and its teams did not play this season.
		return fail("season dates", fmt.Errorf("the schedule of this league is for %d, not %d, so FANTRAX_LEAGUE_ID must name the league of that season", s.start.Year(), year))
	}
	if s.periods, s.teams, _, err = lg.GetScoringPeriodsAndTeams(); err != nil {
		return fail("schedule", err)
	}
	// Without the team, no row is marked, and each playoff day looks like a day
	// with no matchup.
	if _, ok := s.teams[teamID]; !ok {
		return fail("team", fmt.Errorf("FANTRAX_TEAM_ID %q is not a team of this league, and a renewed league has new team IDs", teamID))
	}
	if s.bracket, err = lg.GetPlayoffBracket(); err != nil {
		return fail("playoff bracket", err)
	}
	if s.hitterSlots, err = lg.GetActiveSlots(); err != nil {
		return fail("hitter slots", err)
	}
	if s.pitcherSlots, err = lg.GetPitcherSlots(); err != nil {
		return fail("pitcher slots", err)
	}
	// An empty list is not an error from Fantrax or from the cache: since
	// 2026-12 the public league API answers with a warning that decodes to an
	// empty league (rosterbot-2d8z.2). With no slots, each optimal lineup is
	// worth zero, and the table would look complete.
	if len(s.hitterSlots) == 0 || len(s.pitcherSlots) == 0 {
		return fail("lineup slots", fmt.Errorf("the stored configuration has %d hitter and %d pitcher slots",
			len(s.hitterSlots), len(s.pitcherSlots)))
	}
	hw, err := lg.GetScoringWeights()
	if err != nil {
		return fail("hitter scoring weights", err)
	}
	pw, err := lg.GetPitcherScoringWeights()
	if err != nil {
		return fail("pitcher scoring weights", err)
	}
	if len(hw) == 0 || len(pw) == 0 {
		return fail("scoring weights", fmt.Errorf("the stored configuration has %d hitter and %d pitcher weights", len(hw), len(pw)))
	}
	return s
}

// round returns the bracket round that is played in a weekly period.
func (s season) round(p fantrax.ScoringPeriod) *auth_client.PlayoffRound {
	if s.bracket == nil {
		return nil
	}
	for i := range s.bracket.Rounds {
		if s.bracket.Rounds[i].ScoringPeriod == int(p.Number) {
			return &s.bracket.Rounds[i]
		}
	}
	return nil
}

// scoringDay reports whether the team's lineup counted on that UTC day: each
// day of a regular-season week, and the days of a playoff round in which the
// team had an opponent. When the calendar is unknown, each day counts.
func (s season) scoringDay(teamID, dt string) bool {
	if s.err != nil {
		return true
	}
	for _, p := range s.periods {
		if dt < day(p.StartDate) || dt > day(p.EndDate) {
			continue
		}
		if !p.Playoff {
			return true
		}
		return fantrax.PlayoffStatusFor(s.bracket, teamID, int(p.Number)).Standing == fantrax.PlayoffAlive
	}
	return false
}
