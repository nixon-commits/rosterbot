package seasonreview

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/lineupgap"
	"github.com/nixon-commits/rosterbot/internal/recap"
	"github.com/pmurley/go-fantrax/auth_client"
	"golang.org/x/sync/errgroup"
)

// Efficiency is section 1: how well each team set its lineup.
type Efficiency struct {
	Missing string // why the table is absent; empty when it is present

	TeamID     string
	Start, End time.Time // first and last day of the regular-season weeks read
	Weeks      int
	TeamWeeks  int // regular-season team-weeks read
	Expected   int // regular-season team-weeks in the window
	Regular    []recap.EfficiencyLine
	Pooled     float64
	Median     float64

	// Full is the regular season plus the rounds each team was paired in, for
	// the teams that played a round.
	Full   []recap.EfficiencyLine
	Rounds []RoundResult

	// Errors names each team-week that was not read, so a short table says
	// which part of it is short.
	Errors []string
	// NoPoints names each player-day that counts as zero because the MLB game
	// log behind it could not be read.
	NoPoints []string

	MonthsMissing string
	Months        []MonthEfficiency
}

// RoundResult is one decided playoff pairing.
type RoundResult struct {
	Round         int
	Start, End    time.Time
	Winner, Loser recap.TeamWeek
	// WinnerUnread and LoserUnread say that the team-week was not read. Its
	// points are then the bracket score, and it has no efficiency.
	WinnerUnread, LoserUnread bool
}

// MonthEfficiency is the user's team in one month, from the Lineup Gap Store.
type MonthEfficiency struct {
	Month      string
	Days       int
	Efficiency float64
}

// gradeConcurrency is how many team-weeks are graded at the same time. Each
// one is about eight cache reads.
const gradeConcurrency = 12

func buildEfficiency(src Sources, s season, teamID string, from, through time.Time) Efficiency {
	e := Efficiency{TeamID: teamID}
	e.Months, e.MonthsMissing = monthlyEfficiency(src.Gaps, from, through)
	if s.err != nil {
		e.Missing = s.err.Error()
		return e
	}

	weeks := make([]*recap.Recap, 0, len(s.periods))
	isPlayoff := map[*recap.Recap]fantrax.ScoringPeriod{}
	type job struct {
		week   *recap.Recap
		period fantrax.ScoringPeriod
		teamID string
	}
	var jobs []job
	for _, p := range s.periods {
		if p.EndDate.After(through) {
			continue
		}
		w := &recap.Recap{WeekNumber: int(p.Number), StartDate: p.StartDate, EndDate: p.EndDate}
		teams := teamsIn(s, p)
		if len(teams) == 0 {
			continue
		}
		for _, id := range teams {
			jobs = append(jobs, job{w, p, id})
		}
		if p.Playoff {
			isPlayoff[w] = p
		} else {
			e.Weeks++
			e.Expected += len(teams)
			if e.Start.IsZero() || p.StartDate.Before(e.Start) {
				e.Start = p.StartDate
			}
			if p.EndDate.After(e.End) {
				e.End = p.EndDate
			}
		}
		weeks = append(weeks, w)
	}
	if len(jobs) == 0 {
		e.Missing = fmt.Sprintf("no matchup week was complete by %s", day(through))
		return e
	}

	var mu sync.Mutex
	g := new(errgroup.Group)
	g.SetLimit(gradeConcurrency)
	for _, j := range jobs {
		g.Go(func() error {
			tw, days, err := recap.GradeTeamWeek(src.League, j.teamID, s.teams[j.teamID],
				j.period.StartDate, j.period.EndDate, s.start, s.hitterSlots, s.pitcherSlots,
				".cache", fantrax.PastPeriodTTL)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				e.Errors = append(e.Errors, fmt.Sprintf("week %d, %s: %v", j.period.Number, s.teams[j.teamID], err))
				return nil
			}
			j.week.Teams = append(j.week.Teams, tw)
			for _, d := range days {
				for _, p := range d.Players {
					if p.PointsMissing {
						e.NoPoints = append(e.NoPoints, fmt.Sprintf("%s, %s, %s", day(d.Date), s.teams[j.teamID], p.Name))
					}
				}
			}
			if !j.period.Playoff {
				e.TeamWeeks++
			}
			return nil
		})
	}
	_ = g.Wait() // each job records its own error above and returns nil
	sort.Strings(e.Errors)
	sort.Strings(e.NoPoints)

	var regular []*recap.Recap
	for _, w := range weeks {
		sort.Slice(w.Teams, func(i, j int) bool { return w.Teams[i].TeamID < w.Teams[j].TeamID })
		w.Matchups = scoringWeekRows(w.Teams)
		p, playoff := isPlayoff[w]
		if !playoff {
			regular = append(regular, w)
			continue
		}
		e.Rounds = append(e.Rounds, roundResults(s.round(p), w)...)
	}
	e.Regular = recap.SeasonEfficiency(regular)
	if len(e.Regular) == 0 {
		e.Missing = "no team-week could be read"
		if len(e.Errors) > 0 {
			e.Missing += " (first error: " + e.Errors[0] + ")"
		}
		return e
	}
	e.Pooled, e.Median = leagueEfficiency(e.Regular)

	inBracket := map[string]bool{}
	for _, r := range e.Rounds {
		inBracket[r.Winner.TeamID], inBracket[r.Loser.TeamID] = true, true
	}
	for _, l := range recap.SeasonEfficiency(weeks) {
		if inBracket[l.TeamID] {
			l.Rank = len(e.Full) + 1
			e.Full = append(e.Full, l)
		}
	}
	return e
}

// teamsIn lists the teams that had a scoring matchup in a period.
//
// The regular-season pairings are not in the stores: allMatchups keeps them in
// memory only. The efficiency does not need them. In a league with an even
// number of teams each team plays each regular-season week, so the list is all
// teams. The playoff pairings are in the stored bracket.
func teamsIn(s season, p fantrax.ScoringPeriod) []string {
	var ids []string
	if !p.Playoff {
		for id := range s.teams {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids
	}
	r := s.round(p)
	if r == nil {
		return nil
	}
	for _, m := range r.Matchups {
		if paired(m) {
			ids = append(ids, m.Home.TeamID, m.Away.TeamID)
		}
	}
	sort.Strings(ids)
	return ids
}

func paired(m auth_client.PlayoffMatchup) bool {
	return m.Home.Kind == auth_client.PlayoffSlotTeam && m.Away.Kind == auth_client.PlayoffSlotTeam
}

// scoringWeekRows gives one row for each team, so recap.SeasonEfficiency counts
// the week for it. A row has no opponent on purpose: it records that the team
// had a matchup, and it does not invent which one.
func scoringWeekRows(teams []recap.TeamWeek) []recap.MatchupResult {
	rows := make([]recap.MatchupResult, 0, len(teams))
	for _, t := range teams {
		rows = append(rows, recap.MatchupResult{HomeTeamID: t.TeamID})
	}
	return rows
}

// roundResults lists the decided pairings of a round. The bracket decides what
// is a result, so a team-week that could not be read does not remove the round.
func roundResults(r *auth_client.PlayoffRound, w *recap.Recap) []RoundResult {
	if r == nil {
		return nil
	}
	byID := map[string]recap.TeamWeek{}
	for _, t := range w.Teams {
		byID[t.TeamID] = t
	}
	var out []RoundResult
	for _, m := range r.Matchups {
		if !paired(m) || !m.Scored || m.HomeScore == m.AwayScore {
			continue
		}
		side := func(slot auth_client.PlayoffSlot, score float64) (recap.TeamWeek, bool) {
			if tw, ok := byID[slot.TeamID]; ok {
				return tw, false
			}
			return recap.TeamWeek{TeamID: slot.TeamID, TeamName: slot.TeamName, ActualPts: score}, true
		}
		home, homeUnread := side(m.Home, m.HomeScore)
		away, awayUnread := side(m.Away, m.AwayScore)
		res := RoundResult{Round: r.Number, Start: w.StartDate, End: w.EndDate,
			Winner: home, WinnerUnread: homeUnread, Loser: away, LoserUnread: awayUnread}
		if m.AwayScore > m.HomeScore {
			res.Winner, res.WinnerUnread, res.Loser, res.LoserUnread = away, awayUnread, home, homeUnread
		}
		out = append(out, res)
	}
	return out
}

func leagueEfficiency(lines []recap.EfficiencyLine) (pooled, med float64) {
	var actual, optimal float64
	rates := make([]float64, 0, len(lines))
	for _, l := range lines {
		actual += l.Actual
		optimal += l.Optimal
		rates = append(rates, l.Efficiency)
	}
	if optimal > 0 {
		pooled = actual / optimal
	}
	return pooled, median(rates)
}

func monthlyEfficiency(gaps lineupgap.Reader, from, through time.Time) ([]MonthEfficiency, string) {
	if gaps == nil {
		return nil, "no Lineup Gap Store is configured"
	}
	rows, err := gaps.ReadAll()
	if err != nil {
		return nil, fmt.Sprintf("the Lineup Gap Store could not be read: %v", err)
	}
	type acc struct {
		days            int
		actual, optimal float64
	}
	byMonth := map[string]*acc{}
	for _, r := range rows {
		if len(r.Dt) < 7 || !inWindow(r.Dt, from, through) {
			continue
		}
		a := byMonth[r.Dt[:7]]
		if a == nil {
			a = &acc{}
			byMonth[r.Dt[:7]] = a
		}
		a.days++
		a.actual += r.ActualPts
		a.optimal += r.OptimalPts
	}
	var out []MonthEfficiency
	for m, a := range byMonth {
		if a.optimal <= 0 {
			continue
		}
		out = append(out, MonthEfficiency{Month: m, Days: a.days, Efficiency: a.actual / a.optimal})
	}
	if len(out) == 0 {
		return nil, "the Lineup Gap Store has no graded day in the window"
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Month < out[j].Month })
	return out, ""
}
