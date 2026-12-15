package fantrax

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gofantrax "github.com/pmurley/go-fantrax"
)

// refusedLeagueInfo is the answer of getLeagueInfo measured on 2026-12-15. The
// HTTP status is 200, so the fork decodes it into an empty LeagueInfo.
const refusedLeagueInfo = `{"error":{"onScreen":false,"code":"WARNING","message":"This API requires an API key. Contact Fantrax support to request access."}}`

const goodLeagueInfo = `{
  "rosterInfo":{"positionConstraints":{"C":{"maxActive":1},"OF":{"maxActive":2},"P":{"maxActive":3}}},
  "scoringSystem":{"scoringCategorySettings":[
    {"group":{"code":"BASEBALL_HITTING"},"configs":[{"points":4,"scoringCategory":{"shortName":"HR"}}]},
    {"group":{"code":"BASEBALL_PITCHING"},"configs":[{"points":3,"scoringCategory":{"shortName":"IP"}}]}]}}`

func leagueInfoClient(t *testing.T, cacheDir, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return &Client{
		public:   &gofantrax.Client{BaseURL: srv.URL, HTTPClient: srv.Client()},
		leagueID: "lg1",
		cacheDir: cacheDir,
	}
}

// ruleReads is every read of the league rules. Each one gives its size.
var ruleReads = []struct {
	name, key string
	want      int
	good      string // a stored value with `want` entries
	empty     string
	read      func(*Client) (int, error)
}{
	{"hitter slots", "fantrax-hitter-slots-lg1", 3,
		`[{"PosID":"001","PosName":"C"},{"PosID":"012","PosName":"OF"},{"PosID":"012","PosName":"OF"}]`, `null`,
		func(c *Client) (int, error) { v, err := c.GetActiveSlots(); return len(v), err }},
	{"pitcher slots", "fantrax-pitcher-slots-lg1", 3,
		`[{"PosID":"017","PosName":"P"},{"PosID":"017","PosName":"P"},{"PosID":"017","PosName":"P"}]`, `null`,
		func(c *Client) (int, error) { v, err := c.GetPitcherSlots(); return len(v), err }},
	{"hitter weights", "fantrax-hitter-scoring-lg1", 1, `{"HR":4}`, `{}`,
		func(c *Client) (int, error) { v, err := c.GetScoringWeights(); return len(v), err }},
	{"pitcher weights", "fantrax-pitcher-scoring-lg1", 1, `{"IP":3}`, `{}`,
		func(c *Client) (int, error) { v, err := c.GetPitcherScoringWeights(); return len(v), err }},
}

func storeRule(t *testing.T, dir, key, data string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(dir, key+".json")
	env := fmt.Sprintf(`{"fetched_at":%q,"data":%s}`, time.Now().Add(-age).Format(time.RFC3339), data)
	if err := os.WriteFile(path, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// An empty rule set scores every player at zero, and an empty slot list leaves
// nothing to optimize into. Neither may look like an answer.
func TestLeagueRules_RefusedAnswerIsAnError(t *testing.T) {
	for _, cached := range []bool{false, true} {
		for _, r := range ruleReads {
			t.Run(fmt.Sprintf("%s/cache=%v", r.name, cached), func(t *testing.T) {
				dir := ""
				if cached {
					dir = t.TempDir()
				}
				n, err := r.read(leagueInfoClient(t, dir, refusedLeagueInfo))
				if err == nil {
					t.Fatalf("got %d entries and no error, want an error", n)
				}
				if cached {
					if _, serr := os.Stat(filepath.Join(dir, r.key+".json")); !os.IsNotExist(serr) {
						t.Errorf("the refused answer was stored (stat: %v)", serr)
					}
				}
			})
		}
	}
}

// The last good copy must survive a refused answer, at any age.
func TestLeagueRules_RefusedAnswerServesAndKeepsTheLastGoodCopy(t *testing.T) {
	for _, r := range ruleReads {
		t.Run(r.name, func(t *testing.T) {
			dir := t.TempDir()
			path := storeRule(t, dir, r.key, r.good, 30*24*time.Hour)
			before, _ := os.ReadFile(path)
			n, err := r.read(leagueInfoClient(t, dir, refusedLeagueInfo))
			if err != nil || n != r.want {
				t.Fatalf("got %d entries, err %v; want %d from the stored copy", n, err, r.want)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("the stored copy changed:\n%s", after)
			}
		})
	}
}

// Code from before this guard can have stored an empty value. It is not a copy
// to serve, not even when it is fresh.
func TestLeagueRules_StoredEmptyValueIsNotServed(t *testing.T) {
	for _, r := range ruleReads {
		t.Run(r.name, func(t *testing.T) {
			dir := t.TempDir()
			storeRule(t, dir, r.key, r.empty, time.Minute)
			if n, err := r.read(leagueInfoClient(t, dir, refusedLeagueInfo)); err == nil {
				t.Errorf("refused: got %d entries and no error", n)
			}
			if n, err := r.read(leagueInfoClient(t, dir, goodLeagueInfo)); err != nil || n != r.want {
				t.Errorf("good answer: got %d entries, err %v; want %d", n, err, r.want)
			}
		})
	}
}

// A fresh copy is served with no request, as before.
func TestLeagueRules_FreshCopyNeedsNoRequest(t *testing.T) {
	for _, r := range ruleReads {
		t.Run(r.name, func(t *testing.T) {
			dir := t.TempDir()
			storeRule(t, dir, r.key, r.good, time.Hour)
			if n, err := r.read(&Client{leagueID: "lg1", cacheDir: dir}); err != nil || n != r.want {
				t.Errorf("got %d entries, err %v; want %d", n, err, r.want)
			}
		})
	}
}

func TestLeagueRules_ErrorNamesTheLeague(t *testing.T) {
	_, err := leagueInfoClient(t, "", refusedLeagueInfo).GetScoringWeights()
	if err == nil || !strings.Contains(err.Error(), "lg1") {
		t.Errorf("err = %v, want one that names league lg1", err)
	}
}
