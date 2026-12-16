package scoring

import "slices"

// The three categories that are single-game events. bonus.go scores them, and
// hitterStats and pitcherStats do not have them.
var (
	hitterEvents  = []string{"CYC"}
	pitcherEvents = []string{"NH", "PG"}
)

// KnownHitter says if this package can score a hitting category. A league that
// gives points for another one must be refused: ApplyHitter ignores a weight
// with no stat, so the category would be worth zero with no word.
func KnownHitter(category string) bool {
	_, ok := hitterStats(HitterLine{})[category]
	return ok || slices.Contains(hitterEvents, category)
}

// KnownPitcher is KnownHitter for a pitching category.
func KnownPitcher(category string) bool {
	_, ok := pitcherStats(PitcherLine{})[category]
	return ok || slices.Contains(pitcherEvents, category)
}

// noProjection is the pitching stats that the code scores and the projections
// do not give. They were zero for all 5,171 pitchers in the Steamer preseason
// file of December 2026.
var noProjection = []string{"BK", "BS", "CG", "PKO", "SHO", "WP"}

// NotProjected returns the categories that the league scores and the
// projections do not have, hitting first. A projection is too low by what they
// are worth. They are not a reason to refuse a league: the original league
// scores CYC, NH, PG and SHO.
func NotProjected(hitter, pitcher Weights) []string {
	var out []string
	add := func(w Weights, categories ...string) {
		for _, c := range slices.Sorted(slices.Values(categories)) {
			if w[c] != 0 {
				out = append(out, c)
			}
		}
	}
	add(hitter, hitterEvents...)
	add(pitcher, slices.Concat(pitcherEvents, noProjection)...)
	return out
}
