package dynasty

import (
	"sort"
	"strings"
	"time"

	"github.com/nixon-commits/rosterbot/internal/sleeper"
)

// SnapPlayer is one player as the daily pickups snapshot records them: the
// fields the role-change detector compares day over day, nothing else. Kept
// small on purpose — about 900 rows a day are archived forever (measured
// 2026-09-30: 897 rosterable on-club players, out of 2,758 on-club before the
// position filter; the archive is NoBackfill: Sleeper keeps no depth-chart
// history).
type SnapPlayer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Team     string `json:"team"`
	Position string `json:"position"`
	// FantasyPositions are the roster-slot positions Sleeper files the player
	// under (a CB is a DB, a fullback an RB). Omitted when it only repeats
	// Position, because every archived row is kept forever.
	FantasyPositions   []string `json:"fantasy_positions,omitempty"`
	DepthChartPosition string   `json:"depth_chart_position,omitempty"`
	// DepthChartOrder is 0 when Sleeper listed no slot (its JSON null); the
	// detector treats 0 as "unlisted", distinct from 2+.
	DepthChartOrder int    `json:"depth_chart_order,omitempty"`
	InjuryStatus    string `json:"injury_status,omitempty"`
	Status          string `json:"status,omitempty"`
}

// PlayerSnapshot is one capture of the filtered player dump. HasDepthData
// is true when at least one included player has DepthChartOrder > 0, so a
// stale cache from an older binary (which has no depth-chart fields) can be
// distinguished from a capture with genuinely no depth data.
type PlayerSnapshot struct {
	CapturedAt   time.Time             `json:"captured_at"`
	Players      map[string]SnapPlayer `json:"players"`
	HasDepthData bool                  `json:"has_depth_data"`
	// Positions is the sorted position set the capture was filtered to. It is
	// what tells "this player was not on a club" apart from "this capture did
	// not look at his position": the set is the union of every discovered
	// league's slots, so it widens when a league is added. A capture written
	// before 2026-12-15 carries none; see covers.
	Positions []string `json:"positions,omitempty"`
}

// covers reports whether this capture would have held p had p been on a club,
// which is what makes p's ABSENCE evidence. A position outside the capture's
// filter was never looked at, so an absence there says nothing.
//
// A capture written before Positions was recorded is judged on the positions
// its own players carry, against p's Position ALONE: the builds that wrote
// those captures filtered on that field and ignored fantasy positions, so a
// cornerback or a fullback was never in one whatever his fantasy position. The
// inferred set differs from the real one only for a position nobody on any
// club played, and errs toward "not covered": one missed first diff, never a
// flood.
func (s PlayerSnapshot) covers(p SnapPlayer) bool {
	if len(s.Positions) == 0 {
		for _, q := range s.Players {
			if q.Position == p.Position {
				return true
			}
		}
		return false
	}
	set := make(map[string]bool, len(s.Positions))
	for _, pos := range s.Positions {
		set[pos] = true
	}
	return p.EligibleAt(set)
}

// EligibleAt reports whether a roster slot for any of positions accepts p.
func (p SnapPlayer) EligibleAt(positions map[string]bool) bool {
	return eligibleAt(p.Position, p.FantasyPositions, positions)
}

// EligibleAt reports whether a roster slot for any of positions accepts r.
func (r RoleChange) EligibleAt(positions map[string]bool) bool {
	return eligibleAt(r.Position, r.FantasyPositions, positions)
}

// eligibleAt is the ONE position test the capture filter, the coverage check
// and the per-league filters share. Sleeper's position for a defender is the
// football one (DE, DT, CB, S) while a roster slot names the fantasy group
// (DL, LB, DB), which is only in fantasy_positions (rosterbot-8vz7). Position
// is tested too, because the feed leaves the list empty for some players.
func eligibleAt(position string, fantasy []string, positions map[string]bool) bool {
	if positions[position] {
		return true
	}
	for _, f := range fantasy {
		if positions[f] {
			return true
		}
	}
	return false
}

// distinctFantasyPositions is the list as SnapPlayer stores it: nil when it
// only repeats position.
func distinctFantasyPositions(position string, fantasy []string) []string {
	if len(fantasy) == 1 && fantasy[0] == position {
		return nil
	}
	return fantasy
}

// sortedPositions is the set's members in order, so an unchanged set archives
// as unchanged bytes.
func sortedPositions(set map[string]bool) []string {
	var out []string
	for p, in := range set {
		if in {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// slotPositions expands a Sleeper roster slot into the positions it accepts.
// Plain position names map to themselves; bench, IR and taxi are not lineup
// slots and contribute nothing.
var slotPositions = map[string][]string{
	"FLEX":       {"RB", "WR", "TE"},
	"SUPER_FLEX": {"QB", "RB", "WR", "TE"},
	"REC_FLEX":   {"WR", "TE"},
	"WRRB_FLEX":  {"RB", "WR"},
	"IDP_FLEX":   {"DL", "LB", "DB"},
	"BN":         nil,
	"IR":         nil,
	"TAXI":       nil,
}

// RosterablePositions is the union of positions any of the leagues can start
// — the filter that keeps a kicker out of a league with no K slot (measured
// 2026-09-20: Sleeper's top-50 trending adds were 8 unrostered names, every
// one a K or DEF the dynasty league cannot roster).
func RosterablePositions(leagues []sleeper.League) map[string]bool {
	out := map[string]bool{}
	for _, lg := range leagues {
		for _, slot := range lg.RosterPositions {
			if exp, known := slotPositions[slot]; known {
				for _, p := range exp {
					out[p] = true
				}
				continue
			}
			out[slot] = true
		}
	}
	return out
}

// BuildPlayerSnapshot filters the dump to players on an NFL club at a
// rosterable position (by position or fantasy position, see eligibleAt) and flattens the nullable depth-chart order. Sets
// HasDepthData to true when at least one included player has DepthChartOrder > 0,
// and records the position set the capture was filtered to.
func BuildPlayerSnapshot(now time.Time, players map[string]sleeper.Player, positions map[string]bool) PlayerSnapshot {
	snap := PlayerSnapshot{
		CapturedAt: now.UTC(),
		Players:    make(map[string]SnapPlayer, len(players)/4),
		Positions:  sortedPositions(positions),
	}
	for id, p := range players {
		if p.Team == "" || !eligibleAt(p.Position, p.FantasyPositions, positions) {
			continue
		}
		order := 0
		if p.DepthChartOrder != nil {
			order = *p.DepthChartOrder
		}
		if order > 0 {
			snap.HasDepthData = true
		}
		snap.Players[id] = SnapPlayer{
			ID: id, Name: PlayerDisplayName(p), Team: p.Team, Position: p.Position,
			FantasyPositions:   distinctFantasyPositions(p.Position, p.FantasyPositions),
			DepthChartPosition: p.DepthChartPosition, DepthChartOrder: order,
			InjuryStatus: p.InjuryStatus, Status: p.Status,
		}
	}
	return snap
}

// PlayerDisplayName is the one spelling of a Sleeper player's name this
// package uses; playerDisplayName in aggregate.go delegates to it.
func PlayerDisplayName(p sleeper.Player) string {
	return strings.TrimSpace(p.FirstName + " " + p.LastName)
}
