package seasonreview

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/nixon-commits/rosterbot/internal/analysis"
	"github.com/nixon-commits/rosterbot/internal/report"
)

// Projections is section 2: the rank skill of each projection system.
type Projections struct {
	Missing string

	First, Last string // first and last graded day
	Split       time.Time
	Systems     []SystemSkill
	Pairs       []PairedSkill
	// Withheld repeats the systems that have a known-stale capture in the
	// window (analysis.ExcludedGrade), computed without those days.
	Withheld []SystemSkill
	// WithheldPairs repeats the comparisons that those days are part of.
	WithheldPairs []PairedSkill
}

// SystemSkill is one system over the days it was graded.
type SystemSkill struct {
	System     string
	Graded     int // days with a graded row
	Days       int // days with a rank correlation; a day with too few players has none
	PlayerDays int
	Rho        float64 // mean daily Spearman, hitters and pitchers in one list
	HitterRho  Mean
	PitcherRho Mean
	MAE        float64
	HitterBias Mean
	// PitcherBias is the complete window. PitcherBefore and PitcherAfter are
	// its two parts when a capture split is set.
	PitcherBias, PitcherBefore, PitcherAfter Mean
}

// Mean is an average with its sample size. N is zero when there is no data,
// and then V has no meaning.
type Mean struct {
	V float64
	N int
}

// PairedSkill compares two systems on the days that both were graded.
type PairedSkill struct {
	A, B      string
	Days      int
	MeanDelta float64 // rho of A minus rho of B
	SD        float64
	ABetter   int
}

func buildProjections(r analysis.Reader, from, through, split time.Time) Projections {
	if r == nil {
		return Projections{Missing: "no Analysis Store is configured"}
	}
	rows, err := r.ReadAll()
	if err != nil {
		return Projections{Missing: fmt.Sprintf("the Analysis Store could not be read: %v", err)}
	}
	p := Projections{Split: split}
	bySystem := map[string][]analysis.GradeRow{}
	withheld := map[string]bool{}
	for _, row := range rows {
		// A legacy row was graded before the shadow capture, for one system
		// only. It would give that system days that no other system had.
		if row.Legacy || !inWindow(row.Dt, from, through) {
			continue
		}
		bySystem[row.System] = append(bySystem[row.System], row)
		if analysis.ExcludedGrade(row.Dt, row.System) {
			withheld[row.System] = true
		}
		if p.First == "" || row.Dt < p.First {
			p.First = row.Dt
		}
		if row.Dt > p.Last {
			p.Last = row.Dt
		}
	}
	if len(bySystem) == 0 {
		return Projections{Missing: "the Analysis Store has no graded day in the window"}
	}

	rhos := map[string]map[string]float64{}
	clean := map[string]map[string]float64{} // without the withheld days
	for sys, rs := range bySystem {
		rhos[sys] = report.DailyRho(rs)
		clean[sys] = rhos[sys]
		p.Systems = append(p.Systems, systemSkill(sys, rs, split))
		if withheld[sys] {
			var kept []analysis.GradeRow
			for _, row := range rs {
				if !analysis.ExcludedGrade(row.Dt, sys) {
					kept = append(kept, row)
				}
			}
			clean[sys] = report.DailyRho(kept)
			p.Withheld = append(p.Withheld, systemSkill(sys, kept, split))
		}
	}
	byRho := func(s []SystemSkill) func(i, j int) bool {
		return func(i, j int) bool {
			if s[i].Rho != s[j].Rho {
				return s[i].Rho > s[j].Rho
			}
			return s[i].System < s[j].System
		}
	}
	sort.Slice(p.Systems, byRho(p.Systems))
	sort.Slice(p.Withheld, byRho(p.Withheld))
	for i, a := range p.Systems {
		for _, b := range p.Systems[i+1:] {
			if pair := pairSkill(a.System, b.System, rhos[a.System], rhos[b.System]); pair.Days > 0 {
				p.Pairs = append(p.Pairs, pair)
			}
			if !withheld[a.System] && !withheld[b.System] {
				continue
			}
			if pair := pairSkill(a.System, b.System, clean[a.System], clean[b.System]); pair.Days > 0 {
				p.WithheldPairs = append(p.WithheldPairs, pair)
			}
		}
	}
	return p
}

func systemSkill(sys string, rows []analysis.GradeRow, split time.Time) SystemSkill {
	s := SystemSkill{System: sys, PlayerDays: len(rows)}
	graded := map[string]bool{}
	var hitters, pitchers []analysis.GradeRow
	var absErr, hit, pit, before, after []float64
	for _, r := range rows {
		graded[r.Dt] = true
		diff := r.Projected - r.Actual
		absErr = append(absErr, math.Abs(diff))
		if !r.IsPitcher {
			hitters = append(hitters, r)
			hit = append(hit, diff)
			continue
		}
		pitchers = append(pitchers, r)
		pit = append(pit, diff)
		if split.IsZero() {
			continue
		}
		if r.Dt < day(split) {
			before = append(before, diff)
		} else {
			after = append(after, diff)
		}
	}
	s.Graded = len(graded)
	all := meanOfDays(report.DailyRho(rows))
	s.Rho, s.Days = all.V, all.N
	s.HitterRho, s.PitcherRho = meanOfDays(report.DailyRho(hitters)), meanOfDays(report.DailyRho(pitchers))
	s.MAE = meanOf(absErr).V
	s.HitterBias, s.PitcherBias = meanOf(hit), meanOf(pit)
	s.PitcherBefore, s.PitcherAfter = meanOf(before), meanOf(after)
	return s
}

func pairSkill(a, b string, ra, rb map[string]float64) PairedSkill {
	p := PairedSkill{A: a, B: b}
	var diffs []float64
	for _, d := range sortedKeys(ra) {
		other, ok := rb[d]
		if !ok {
			continue
		}
		diff := ra[d] - other
		diffs = append(diffs, diff)
		if diff > 0 {
			p.ABetter++
		}
	}
	p.Days = len(diffs)
	p.MeanDelta = meanOf(diffs).V
	p.SD = stdev(diffs)
	return p
}

func meanOfDays(m map[string]float64) Mean {
	vals := make([]float64, 0, len(m))
	for _, d := range sortedKeys(m) {
		vals = append(vals, m[d])
	}
	return meanOf(vals)
}

func meanOf(xs []float64) Mean {
	if len(xs) == 0 {
		return Mean{}
	}
	var sum float64
	for _, x := range xs {
		sum += x
	}
	return Mean{V: sum / float64(len(xs)), N: len(xs)}
}

func stdev(xs []float64) float64 {
	if len(xs) < 2 {
		return 0
	}
	m := meanOf(xs).V
	var ss float64
	for _, x := range xs {
		ss += (x - m) * (x - m)
	}
	return math.Sqrt(ss / float64(len(xs)-1))
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	mid := len(s) / 2
	if len(s)%2 == 1 {
		return s[mid]
	}
	return (s[mid-1] + s[mid]) / 2
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
