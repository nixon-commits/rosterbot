package fantrax

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/nixon-commits/rosterbot/internal/cache"
	"github.com/nixon-commits/rosterbot/internal/teams"
	"github.com/pmurley/go-fantrax/auth_client"
	"github.com/pmurley/go-fantrax/models"
)

// DayPlayerFP is one player's per-day fantasy-points snapshot, derived by
// diffing consecutive YTD roster snapshots.
type DayPlayerFP struct {
	PlayerID      string   `json:"player_id"`
	Name          string   `json:"name"`
	MLBTeam       string   `json:"mlb_team"`
	PosShortNames string   `json:"pos_short_names"`
	SlotPosID     string   `json:"slot_pos_id"`
	StatusID      string   `json:"status_id"`
	FPts          float64  `json:"fpts"`
	Active        bool     `json:"active"`
	HadGame       bool     `json:"had_game"`
	IsPitcher     bool     `json:"is_pitcher"`
	Positions     []string `json:"positions,omitempty"`
	// needsBackfill is set when diffYTD couldn't compute a reliable delta —
	// either because the player first appeared on the team's snapshot mid-window
	// (delta zeroed to avoid leaking pre-team YTD) or because they crossed
	// between the hitter and pitcher tables (role-specific YTDs can't be
	// subtracted). It is an internal implementation detail: DailyFantasyPoints
	// resolves every flagged row (via backfillDailyFPts) before returning, so
	// the field is unexported and never leaks to callers.
	needsBackfill bool
	// PointsMissing says that FPts is a placeholder zero: the row needed an MLB
	// game log and the backfill could not get one. The soft-fail keeps the row,
	// so a caller that reports totals uses this to say that they are low. It is
	// not in the JSON, so no stored or printed row changes.
	PointsMissing bool `json:"-"`
}

// DayRoster bundles every player's per-day FPts snapshot for a single date.
type DayRoster struct {
	Date    time.Time     `json:"date"`
	Period  DailyPeriod   `json:"period"`
	Players []DayPlayerFP `json:"players"`
}

// playerYTD holds a single player's YTD values as extracted from one roster snapshot.
type playerYTD struct {
	PlayerID      string
	Name          string
	MLBTeam       string
	PosShortNames string
	Positions     []string
	SlotPosID     string
	StatusID      string
	FPts          float64
	GP            int
	IsPitcher     bool
}

// periodSnapshot is the cacheable extracted YTD view for one scoring period.
type periodSnapshot struct {
	Hitters  map[string]playerYTD `json:"hitters"`
	Pitchers map[string]playerYTD `json:"pitchers"`
}

// DailyFantasyPoints walks every day in [start, end] (inclusive) and returns a
// per-day snapshot of each rostered player's fantasy points. FPts are derived
// by diffing consecutive YTD roster snapshots fetched in MLB stats mode
// (StatsType=1) so that bench-day production is visible to hindsight callers.
// Players seen for the first time in the window have their delta zeroed so the
// cumulative pre-window YTD doesn't leak in as same-day production.
//
// Those first-appearance rows (and two-way role crossings) can't be diffed from
// the YTD snapshots, so before returning, DailyFantasyPoints resolves them
// internally from each player's MLB statsapi game log (via backfillDailyFPts).
// Callers therefore never receive placeholder zeros and never need a second
// call. This is a SOFT-FAIL step by design: any statsapi/name-resolution error
// is logged and swallowed, leaving the affected rows at their defensive zero —
// a transient upstream hiccup must never break a recap, backtest, or lineup run.
// The backfill is bounded to a handful of game-log fetches per window and is a
// no-op when no rows are flagged, so it doesn't change the network profile of a
// window with no mid-period first appearances.
func (c *Client) DailyFantasyPoints(
	teamID string,
	start, end time.Time,
	seasonStart time.Time,
	cacheDir string,
	cacheTTL time.Duration,
) ([]DayRoster, error) {
	if end.Before(start) {
		return nil, fmt.Errorf("end %s before start %s", end.Format("2006-01-02"), start.Format("2006-01-02"))
	}

	// snapCacheFor builds a per-period cache so the long, immutable-period TTL
	// the caller passes (PastPeriodTTL for recap/backtest) is never applied to
	// the live current/future period. Without this, a current-period snapshot
	// cached before the day's games (e.g. an early hourly run) is served stale
	// for the rest of the day, zeroing that day's deltas — which made a
	// Sunday-night recap render scores short by exactly today's points and drop
	// the WP curves (see cappedTTL). cacheTTL==0 (--no-cache / hermetic tests)
	// keeps caching off.
	//
	// The current-period boundary is computed once from seasonStart (already in
	// scope) rather than via c.periodCachePolicy, which reads the season range on
	// every call — calling it per period here added ~one network round-trip per
	// period × team × week (a ~10x slowdown on a full site build).
	//
	// Volatile periods (current/future AND the last few closed periods) use the
	// short TTL; only safely-immutable past periods get the caller's long TTL.
	// The recently-closed window matters because Fantrax's StatsType=1 roster
	// YTD lags the live score by up to ~a day on the final day's games — without
	// it, a snapshot cached during the lag window (e.g. a Sunday-night build)
	// stays pinned for the whole (now unbounded) past-period TTL and every later
	// rebuild (the weekly recap-site re-renders every week) reuses the stale
	// value. That was survivable when the pin expired after 30 days; it is not
	// now, which is why snapshotTTL is the load-bearing guard rather than a
	// nicety.
	curPeriod := c.DailyPeriodFor(seasonStart, time.Now().UTC())
	season := seasonStart.Year()
	snapCacheFor := func(period DailyPeriod) *cache.FileCache[periodSnapshot] {
		return cache.New[periodSnapshot](cacheDir, snapshotTTL(cacheTTL, period, curPeriod))
	}

	// Baseline YTD from the day before `start` so the first day in range
	// yields a single-day delta.
	prevHitters := map[string]playerYTD{}
	prevPitchers := map[string]playerYTD{}
	dayBefore := start.AddDate(0, 0, -1)
	if !dayBefore.Before(seasonStart) {
		basePeriod := c.DailyPeriodFor(seasonStart, dayBefore)
		if basePeriod >= 1 {
			base, _, err := c.getPeriodSnapshotCached(snapCacheFor(basePeriod), teamID, season, basePeriod)
			if err != nil {
				return nil, fmt.Errorf("baseline snapshot period %d: %w", basePeriod, err)
			}
			prevHitters = base.Hitters
			prevPitchers = base.Pitchers
		}
	}

	var days []DayRoster
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		period := c.DailyPeriodFor(seasonStart, d)
		snap, hitNetwork, err := c.getPeriodSnapshotCached(snapCacheFor(period), teamID, season, period)
		if err != nil {
			return nil, fmt.Errorf("snapshot %s (period %d): %w", d.Format("2006-01-02"), period, err)
		}

		var players []DayPlayerFP
		players = append(players, diffYTD(snap.Hitters, prevHitters, prevPitchers, false)...)
		players = append(players, diffYTD(snap.Pitchers, prevPitchers, prevHitters, true)...)

		days = append(days, DayRoster{
			Date:    d,
			Period:  period,
			Players: players,
		})

		prevHitters = snap.Hitters
		prevPitchers = snap.Pitchers

		// Rate-limit only on real upstream calls; cache hits don't need pacing.
		if hitNetwork {
			time.Sleep(200 * time.Millisecond)
		}
	}

	// Resolve the placeholder zeros diffYTD left behind (mid-window first
	// appearances and two-way role crossings) from the MLB statsapi game log,
	// so the returned rows never leak needsBackfill to callers. Soft-fail: a
	// statsapi/name-resolution hiccup must never break a recap or backtest — the
	// un-backfilled rows keep the same defensive zero they had before.
	if _, err := c.backfillDailyFPts(days); err != nil {
		fmt.Fprintf(os.Stderr, "WARNING: MLB backfill: %v\n", err)
	}
	for i := range days {
		for j := range days[i].Players {
			p := &days[i].Players[j]
			p.PointsMissing = p.needsBackfill
		}
	}
	return days, nil
}

// diffYTD computes per-day FPts from current vs. prior YTD. The prevSame map is
// the prior snapshot for the same kind (hitters or pitchers); prevOther is the
// other kind. When a player isn't in prevSame the code falls back to prevOther,
// but a fallback hit means the player crossed between hitter/pitcher tables —
// the prior YTD is for a different role and subtracting it produces a phantom
// delta. In that case the delta is zeroed and needsBackfill is set so the
// MLB-statsapi backfill step can compute the real same-day points.
//
// Genuinely new players (waiver pickup or roster addition) are also zeroed +
// flagged: their pre-team YTD would otherwise leak in as same-day production.
func diffYTD(cur, prevSame, prevOther map[string]playerYTD, isPitcher bool) []DayPlayerFP {
	out := make([]DayPlayerFP, 0, len(cur))
	for id, now := range cur {
		pr, existed := prevSame[id]
		crossedKinds := false
		if !existed {
			pr, existed = prevOther[id]
			if existed {
				crossedKinds = true
			}
		}
		deltaFP := now.FPts - pr.FPts
		deltaGP := now.GP - pr.GP
		needsBackfill := false
		if !existed {
			deltaFP = 0
			deltaGP = 0
			needsBackfill = true
		} else if crossedKinds {
			deltaFP = 0
			deltaGP = 0
			needsBackfill = true
		}
		had := deltaFP != 0 || deltaGP > 0
		out = append(out, DayPlayerFP{
			PlayerID:      id,
			Name:          now.Name,
			MLBTeam:       now.MLBTeam,
			PosShortNames: now.PosShortNames,
			Positions:     now.Positions,
			SlotPosID:     now.SlotPosID,
			StatusID:      now.StatusID,
			FPts:          deltaFP,
			Active:        now.StatusID == "1",
			HadGame:       had,
			IsPitcher:     isPitcher,
			needsBackfill: needsBackfill,
		})
	}
	return out
}

// recentPeriodLookback is how many just-closed periods stay on the short
// (volatile) TTL. Fantrax's StatsType=1 roster YTD can keep settling for up to
// ~a day after a period closes, so 3 days gives margin for that lag plus
// timezone slop between the UTC "current period" math and the live data.
const recentPeriodLookback = 3

// periodIsVolatile reports whether a period's snapshot can still change and so
// must not be pinned for the long immutable-past-period TTL. True for the
// current/future periods and the last recentPeriodLookback closed periods.
func periodIsVolatile(period, curPeriod DailyPeriod) bool {
	return period >= curPeriod-recentPeriodLookback
}

// snapshotTTL is the per-period TTL decision shared by the two caller-supplied
// snapshot caches (DailyFantasyPoints's roster stats and GetTeamPitcherStarts's
// pitcher GS). Callers pass one TTL for the whole window — normally
// PastPeriodTTL — and this narrows it to todayTTL for any period that can still
// change. It is the tierFor equivalent for caches whose TTL arrives as an
// argument rather than from a cacheTier.
func snapshotTTL(callerTTL time.Duration, period, curPeriod DailyPeriod) time.Duration {
	if periodIsVolatile(period, curPeriod) {
		return cappedTTL(callerTTL, todayTTL)
	}
	return callerTTL
}

// cappedTTL picks the cache TTL for one period's snapshot: the caller's TTL
// capped to the period's own TTL. A zero callerTTL means caching is disabled
// and is returned as-is. Capping ensures the live current/future period is
// never cached longer than todayTTL even when the caller asks for the long
// immutable-past-period TTL.
func cappedTTL(callerTTL, periodTTL time.Duration) time.Duration {
	if callerTTL == 0 {
		return 0
	}
	if periodTTL < callerTTL {
		return periodTTL
	}
	return callerTTL
}

// fetchPeriodSnapshotFn is the seam that resolves one period's YTD snapshot.
// Production points it at (*Client).fetchPeriodSnapshot (the live Fantrax auth
// call); tests override it to inject canned snapshots so DailyFantasyPoints can
// be exercised end-to-end without a live auth client.
var fetchPeriodSnapshotFn = (*Client).fetchPeriodSnapshot

// getPeriodSnapshotCached fetches a single period's YTD snapshot via the cache.
// The returned bool reports whether the upstream API was actually hit —
// callers use this to skip throttle sleeps on cache hits.
func (c *Client) getPeriodSnapshotCached(
	snapCache *cache.FileCache[periodSnapshot],
	teamID string,
	season int,
	period DailyPeriod,
) (snap periodSnapshot, hitNetwork bool, err error) {
	key := seasonScopedKey(keyRosterStats, teamID, season, int(period))
	snap, err = snapCache.Get(key, func() (periodSnapshot, error) {
		hitNetwork = true
		return fetchPeriodSnapshotFn(c, teamID, period)
	})
	return snap, hitNetwork, err
}

// fetchPeriodSnapshot pulls the raw team roster info for a period and extracts
// hitter + pitcher YTD values.
//
// The read retries (rosterbot-exaf). It is a pure, side-effect-free roster
// fetch, which is the whole safety case — see retry.go, and note the wrap is at
// the CALL SITE rather than in the fork's transport, where it would also cover
// edit_roster/set_period_matchups. A windowed recency fetch makes ~35 of these
// in sequence, so one transport blip anywhere in the walk used to abort the
// entire range: DailyFantasyPoints correctly fails the whole window on any
// single day's error, which makes each individual day a single point of
// failure for the run.
func (c *Client) fetchPeriodSnapshot(teamID string, period DailyPeriod) (periodSnapshot, error) {
	rosterResp, err := withRetry("getTeamRosterInfoRaw", fantraxBackoff, func() (*models.TeamRosterResponse, error) {
		return c.auth.GetTeamRosterInfoRaw(strconv.Itoa(int(period)), teamID,
			auth_client.WithScoringCategoryType("1"),
			auth_client.WithStatsType("1"))
	})
	if err != nil {
		return periodSnapshot{}, fmt.Errorf("get roster for period %d: %w", period, err)
	}
	if len(rosterResp.Responses) == 0 {
		return periodSnapshot{}, fmt.Errorf("no response data in roster")
	}
	tables := rosterResp.Responses[0].Data.Tables
	return playerStatsFromTables(tables), nil
}

// playerStatsFromTables walks the roster tables and extracts YTD snapshots
// for both hitters (scGroup=10) and pitchers (scGroup=20). Rows without an
// `fpts` column or without a scorer ID are skipped.
func playerStatsFromTables(tables []models.RosterTable) periodSnapshot {
	snap := periodSnapshot{
		Hitters:  map[string]playerYTD{},
		Pitchers: map[string]playerYTD{},
	}
	for _, table := range tables {
		isHitGroup := isScGroup(table.SCGroup, 10)
		isPitGroup := isScGroup(table.SCGroup, 20)
		if !isHitGroup && !isPitGroup {
			continue
		}

		fptsIdx := -1
		gpIdx := -1
		for i, col := range table.Header.Cells {
			if col.Key == "fpts" {
				fptsIdx = i
			}
			if col.ShortName == "GP" {
				gpIdx = i
			}
		}

		for _, row := range table.Rows {
			if row.Scorer.Name == "" || row.IsEmptyRosterSlot || row.Scorer.ScorerID == "" {
				continue
			}
			var fpts float64
			if fptsIdx >= 0 && fptsIdx < len(row.Cells) {
				if v, err := strconv.ParseFloat(row.Cells[fptsIdx].Content, 64); err == nil {
					fpts = v
				}
			}
			var gp int
			if gpIdx >= 0 && gpIdx < len(row.Cells) {
				if v, err := strconv.ParseFloat(row.Cells[gpIdx].Content, 64); err == nil {
					gp = int(v)
				}
			}
			y := playerYTD{
				PlayerID:      row.Scorer.ScorerID,
				Name:          row.Scorer.Name,
				MLBTeam:       teams.Normalize(row.Scorer.TeamShortName),
				PosShortNames: row.Scorer.PosShortNames,
				Positions:     append([]string(nil), row.Scorer.PosIDs...),
				SlotPosID:     row.PosID,
				StatusID:      row.StatusID,
				FPts:          fpts,
				GP:            gp,
				IsPitcher:     isPitGroup,
			}
			if isPitGroup {
				snap.Pitchers[y.PlayerID] = y
			} else {
				snap.Hitters[y.PlayerID] = y
			}
		}
	}
	return snap
}

// isScGroup returns true when the interface-typed scGroup field equals want.
// The go-fantrax model leaves it as interface{} — the wire value may be
// string "10"/"20", float64 10/20, or int 10/20.
func isScGroup(scGroup interface{}, want int) bool {
	switch v := scGroup.(type) {
	case string:
		n, err := strconv.Atoi(v)
		return err == nil && n == want
	case float64:
		return int(v) == want
	case int:
		return v == want
	}
	return false
}
