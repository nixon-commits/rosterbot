package report

import (
	"math"
	"sort"

	"github.com/nixon-commits/rosterbot/internal/analysis"
)

// RhoStat is within-day rank skill for one role: the mean of per-day Spearman
// correlations between projected and actual, with the spread across days that
// says whether the mean is real.
//
// It exists because MAE at player-day grain is near-blind to model skill —
// hitter projections barely vary (sd 0.66) against enormous daily outcome
// variance (sd 5.52), so MAE measures baseball, not the model. Rank skill is
// what a lineup optimiser actually consumes: it only ever needs today's roster
// in the right order.
type RhoStat struct {
	Rho          float64 `json:"rho"`          // mean of per-day rho
	SE           float64 `json:"se"`           // sd(daily rho) / sqrt(days)
	Days         int     `json:"days"`         // days meeting minDayRows with defined rho
	DaysPositive int     `json:"daysPositive"` // of those, how many were > 0
}

// minDayRows is the smallest number of graded rows a (day, role) cell needs
// before its Spearman correlation is trusted.
//
// 3 is an empirically calibrated floor, not a guessed one. The original spec
// proposed 5 without measuring it against real data; that failed the
// rosterbot-aei reproduction gate on the pitcher role — most graded days
// carry only 3-4 pitcher rows, so a 5-row floor discards 15 of the 23 usable
// pitcher-days, collapsing the sample to 8 days and inflating rho to +0.53
// (se .106). A threshold sweep against the same 850 production rows shows
// why 3, not 5, is correct:
//
//	threshold  hitters                   pitchers
//	1-2        +0.0944 se .0456  41d     +0.4647 se .1063  32d
//	3          +0.1218 se .0373  40d     +0.4292 se .0982  23d   <- matches
//	4          +0.1218 se .0373  40d     +0.4929 se .0947  18d
//	5          +0.1218 se .0373  40d     +0.5299 se .1062   8d
//	6          +0.1196 se .0382  39d     +0.8143 se .0429   2d
//
// Below 3, thin 1-2-row days enter the hitter mean and inject pure noise
// (rho drops from +0.12 to +0.09 and SE widens). Above 3, the pitcher sample
// collapses toward whichever handful of days happened to carry more rows,
// turning the mean into a near-single-day statistic (rho +0.81 at t=+19 on
// just 2 days by threshold 6) rather than a measurement of skill. 3 is where
// both roles are simultaneously well-supported, and it is the only value
// that reproduces both roles' reference statistics — hitters +0.1218/se
// .0373/40d, pitchers +0.4292/se .0982/23d — measured independently twice by
// hand before this package existed.
const minDayRows = 3

// averageRanks returns 1-based ranks for xs, with tied values sharing the mean
// of the ranks they span. The average-rank correction is what makes Spearman
// valid under ties — and graded rows are full of them, since every player who
// did not play sits at actual = 0.
func averageRanks(xs []float64) []float64 {
	n := len(xs)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return xs[idx[a]] < xs[idx[b]] })

	ranks := make([]float64, n)
	for i := 0; i < n; {
		j := i
		for j+1 < n && xs[idx[j+1]] == xs[idx[i]] {
			j++
		}
		// Positions i..j (0-based) occupy ranks i+1..j+1; their mean is
		// (i+j)/2 + 1. Every member of the tie block gets it.
		avg := float64(i+j)/2 + 1
		for k := i; k <= j; k++ {
			ranks[idx[k]] = avg
		}
		i = j + 1
	}
	return ranks
}

// pearson returns the correlation of xs and ys. ok is false when either vector
// has zero variance, where correlation is undefined rather than zero.
func pearson(xs, ys []float64) (float64, bool) {
	n := float64(len(xs))
	if n < 2 {
		return 0, false
	}
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= n
	my /= n

	var sxy, sxx, syy float64
	for i := range xs {
		dx, dy := xs[i]-mx, ys[i]-my
		sxy += dx * dy
		sxx += dx * dx
		syy += dy * dy
	}
	if sxx == 0 || syy == 0 {
		return 0, false
	}
	return sxy / math.Sqrt(sxx*syy), true
}

// spearman is the tie-corrected rank correlation: Pearson over average ranks.
//
// Do NOT replace this with 1 - 6*sum(d^2)/(n(n^2-1)). That shortcut is only
// valid when there are no ties, and this data always has them.
func spearman(xs, ys []float64) (float64, bool) {
	if len(xs) != len(ys) {
		return 0, false
	}
	return pearson(averageRanks(xs), averageRanks(ys))
}

// DailyRho returns the Spearman correlation of projected against actual for
// each graded day, keyed by date. A day with fewer than minDayRows rows, or
// with no variance in one of the two columns, has no entry.
//
// It is exported for the season review, which pairs two systems day by day and
// so needs the days and not only their mean.
func DailyRho(rows []analysis.GradeRow) map[string]float64 {
	byDay := map[string][]analysis.GradeRow{}
	for _, r := range rows {
		byDay[r.Dt] = append(byDay[r.Dt], r)
	}
	out := make(map[string]float64, len(byDay))
	for d, g := range byDay {
		if len(g) < minDayRows {
			continue
		}
		proj := make([]float64, len(g))
		act := make([]float64, len(g))
		for i, r := range g {
			proj[i] = r.Projected
			act[i] = r.Actual
		}
		if rho, ok := spearman(proj, act); ok {
			out[d] = rho
		}
	}
	return out
}

// withinDayRho groups rows by date, correlates projected against actual within
// each day, and returns the mean across days with its standard error.
//
// Grouping by day first is the whole point: it strips the day effect (weather,
// schedule size, who had a game) and the scale, leaving only "did we order this
// day's players correctly".
//
// Callers must pass a ROLE-FILTERED slice. Pooling hitters and pitchers would
// let a system that merely knows "a starting pitcher outscores a bench catcher"
// post a high rho carrying zero within-role skill — and the optimiser runs the
// two roles in separate passes, so cross-role ordering is information it never
// uses. Returns nil when no day qualifies.
func withinDayRho(rows []analysis.GradeRow) *RhoStat {
	byDay := DailyRho(rows)
	days := make([]string, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days) // deterministic output regardless of map order
	vals := make([]float64, 0, len(days))
	for _, d := range days {
		vals = append(vals, byDay[d])
	}
	if len(vals) == 0 {
		return nil
	}

	var sum float64
	pos := 0
	for _, v := range vals {
		sum += v
		if v > 0 {
			pos++
		}
	}
	mean := sum / float64(len(vals))

	se := 0.0
	if len(vals) > 1 {
		var ss float64
		for _, v := range vals {
			d := v - mean
			ss += d * d
		}
		sd := math.Sqrt(ss / float64(len(vals)-1))
		se = sd / math.Sqrt(float64(len(vals)))
	}
	return &RhoStat{Rho: mean, SE: se, Days: len(vals), DaysPositive: pos}
}
