package statestore

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"github.com/nixon-commits/rosterbot/internal/ndjsonstore"
	"github.com/nixon-commits/rosterbot/internal/statestore/layout"
)

// perLeague says, for EVERY artifact in layout.go, whether another league gets
// its own segment. TestEveryArtifactHasALeagueDecision reads layout.go, so a
// new artifact fails until somebody decides.
var perLeague = map[string]bool{
	// About one league.
	"Analysis Store": true, "Team Value Store": true, "Lineup Gap Store": true,
	"Projection Snapshots": true, "Published Lineup": true, "Claims Ledger": true,
	"Pending Offers": true, "Trade Values Table": true, "Available Player Pool": true,
	"Roster Values": true, "Trade Offer Log": true, "Private Dashboard Reports": true,
	"IL Start Markers": true, "GS Floor Markers": true, "Lineup Apply Markers": true,

	// About a run, a user, or the deployment. The Fantrax cache keys already
	// carry the league id or the team id.
	"TTL Cache": false, "Run Ledger": false, "Run Output": false, "Run Progress": false,
	"Notifications": false, "Fantrax Session": false, "Tenant Roster": false,
	"Daily Archive": false, "Stale Cache Markers": false, "Ops-Alert Markers": false,

	// Football has its own leagues, on Sleeper.
	"Dynasty Value Store": false, "Football Trade Markers": false, "Football Trade Log": false,
	"Football Offer Markers": false, "Football Pickup Markers": false, "Football Pickup Snapshot": false,
}

// declaredArtifacts reads every Artifact literal in layout.go. All() does not
// list each one, so a loop over All() would miss the alert markers.
func declaredArtifacts(t *testing.T) []layout.Artifact {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "layout/layout.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []layout.Artifact
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "Artifact" {
			return true
		}
		var a layout.Artifact
		for _, e := range lit.Elts {
			kv := e.(*ast.KeyValueExpr)
			switch v := kv.Value.(type) {
			case *ast.BasicLit:
				s, err := strconv.Unquote(v.Value)
				if err != nil {
					continue
				}
				switch kv.Key.(*ast.Ident).Name {
				case "Name":
					a.Name = s
				case "S3Prefix":
					a.S3Prefix = s
				case "LocalDir":
					a.LocalDir = s
				}
			case *ast.Ident:
				switch kv.Key.(*ast.Ident).Name {
				case "PerTenant":
					a.PerTenant = v.Name == "true"
				case "PerLeague":
					a.PerLeague = v.Name == "true"
				}
			}
		}
		out = append(out, a)
		return true
	})
	if len(out) < len(layout.All()) {
		t.Fatalf("parsed %d artifacts, All() has %d; the guard would pass with no check", len(out), len(layout.All()))
	}
	return out
}

func TestEveryArtifactHasALeagueDecision(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range declaredArtifacts(t) {
		seen[a.Name] = true
		want, ok := perLeague[a.Name]
		if !ok {
			t.Errorf("%q has no league decision; two leagues would share its keys with no error", a.Name)
			continue
		}
		if a.PerLeague != want {
			t.Errorf("%q PerLeague = %v, want %v", a.Name, a.PerLeague, want)
		}
	}
	for name := range perLeague {
		if !seen[name] {
			t.Errorf("%q is in this list and not in layout.go", name)
		}
	}
}

// The original league keeps every key, byte for byte. The expected value is
// written from the prefix and the tenant only, so it does not depend on the
// code that composes it.
func TestOriginalLeagueKeepsItsKeys(t *testing.T) {
	for _, tenant := range []string{"", "u123"} {
		s := ForLeague("bucket", "", tenant)
		for _, a := range declaredArtifacts(t) {
			wantP, wantD := a.S3Prefix, a.LocalDir
			if a.PerTenant && tenant != "" {
				wantP += "user=u123/"
				wantD += "/user=u123"
			}
			art := artifact{name: a.Name, lay: a}
			if got := s.prefixFor(art); got != wantP {
				t.Errorf("tenant=%q %s: prefix %q, want %q", tenant, a.Name, got, wantP)
			}
			if got := s.dirFor(art); a.LocalDir != "" && got != wantD {
				t.Errorf("tenant=%q %s: dir %q, want %q", tenant, a.Name, got, wantD)
			}
		}
	}
}

// Two leagues must not share a key, and neither may sit inside the other's
// prefix. A store that lists its prefix would then read both.
func TestTwoLeaguesShareNoKey(t *testing.T) {
	const tenant = "u123"
	for _, a := range declaredArtifacts(t) {
		art := artifact{name: a.Name, lay: a}
		orig := ForLeague("b", "", tenant).prefixFor(art)
		two := ForLeague("b", "lg2", tenant).prefixFor(art)
		three := ForLeague("b", "lg3", tenant).prefixFor(art)
		if !a.PerLeague {
			if two != orig {
				t.Errorf("%s: gained a league segment: %q", a.Name, two)
			}
			continue
		}
		if two == three || strings.HasPrefix(two, three) || strings.HasPrefix(three, two) {
			t.Errorf("%s: %q and %q overlap", a.Name, two, three)
		}
		// A league-wide artifact has no user segment, so the other league is
		// below the original prefix. ndjsonstore.ReadAll and the Infra
		// listers skip it there.
		if a.PerTenant && (strings.HasPrefix(two, orig) || strings.HasPrefix(orig, two)) {
			t.Errorf("%s: %q and the original %q overlap", a.Name, two, orig)
		}
	}
}

func TestLeagueSegmentShape(t *testing.T) {
	s := ForLeague("b", "lg2", "u123")
	for art, want := range map[*artifact]string{
		&lineupArtifact:        "lineup/league=lg2/user=u123/",
		&availablePoolArtifact: "pool/league=lg2/",
		&rosterValuesArtifact:  "roster/league=lg2/",
		&runLedgerArtifact:     "runledger/user=u123/",
	} {
		if got := s.prefixFor(*art); got != want {
			t.Errorf("%s: %q, want %q", art.name, got, want)
		}
	}
	if got := s.dirFor(lineupArtifact); got != ".lineup/league=lg2/user=u123" {
		t.Errorf("dir = %q", got)
	}
}

// The original league has no segment, also when a run names it.
func TestLeagueEnv(t *testing.T) {
	for _, c := range []struct{ selected, original, want string }{
		{"", "lg1", ""}, {"lg1", "lg1", ""}, {"lg2", "lg1", "lg2"}, {"", "", ""},
	} {
		t.Setenv("ROSTERBOT_LEAGUE_ID", c.selected)
		t.Setenv("FANTRAX_LEAGUE_ID", c.original)
		if got := League(); got != c.want {
			t.Errorf("selected %q, original %q: League() = %q, want %q", c.selected, c.original, got, c.want)
		}
		if got := FromEnv().league; got != c.want {
			t.Errorf("FromEnv league = %q, want %q", got, c.want)
		}
	}
}

// ndjsonstore is a leaf and does not import layout, so it states the segment
// again. This proves that both agree: a league store's own write must not be
// visible from the original league's root.
func TestOtherLeagueMatchesTheLayout(t *testing.T) {
	mem := ndjsonstore.NewMemStore()
	a := layout.TeamValues
	key := strings.TrimPrefix(a.PrefixIn("lg2", ""), a.S3Prefix) + "dt=2026-07-01/rows.ndjson"
	if err := mem.Put(key, []byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	rows, err := ndjsonstore.ReadAll[map[string]any](mem, "", "rows.ndjson", nil)
	if err != nil || len(rows) != 0 {
		t.Errorf("rows = %v, err = %v; want no row of another league (key %s)", rows, err, key)
	}
}
