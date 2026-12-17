package scoring

import (
	"slices"
	"testing"
)

func TestKnown(t *testing.T) {
	for _, c := range []string{"1B", "GIDP", "XBH", "TB", "CYC"} {
		if !KnownHitter(c) {
			t.Errorf("hitter %s is not known", c)
		}
	}
	for _, c := range []string{"IP", "HLD", "SHO", "PKO", "NH", "PG"} {
		if !KnownPitcher(c) {
			t.Errorf("pitcher %s is not known", c)
		}
	}
	// The same short name in the other group is a different category.
	for _, c := range []string{"", "IP", "AVG", "NH"} {
		if KnownHitter(c) {
			t.Errorf("hitter %q is known", c)
		}
	}
	for _, c := range []string{"", "TB", "ERA", "CYC"} {
		if KnownPitcher(c) {
			t.Errorf("pitcher %q is known", c)
		}
	}
}

func TestNotProjected(t *testing.T) {
	hit := Weights{"HR": 4, "CYC": 50}
	pit := Weights{"IP": 3, "SHO": 10, "NH": 25, "PG": 0}
	if got, want := NotProjected(hit, pit), []string{"CYC", "NH", "SHO"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := NotProjected(Weights{"HR": 4}, Weights{"IP": 3}); len(got) != 0 {
		t.Errorf("got %v, want none", got)
	}
}
