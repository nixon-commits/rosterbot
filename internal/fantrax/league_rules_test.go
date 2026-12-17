package fantrax

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pmurley/go-fantrax/auth_client"
)

func rulesFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "league_rules", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func parseFixture(t *testing.T, name, leagueID string) LeagueRules {
	t.Helper()
	r, err := ParseLeagueRules([]byte(rulesFixture(t, name)), leagueID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func slotNames(ss []Slot) string {
	var out []string
	for _, s := range ss {
		out = append(out, s.PosID+":"+s.PosName)
	}
	return strings.Join(out, " ")
}

// The values below are the ones that the bot stored for the original league on
// 2026-12-13, from the source that Fantrax closed. The fixture is the answer of
// the new source for the same league.
func TestParseLeagueRules_OriginalLeagueDoesNotChange(t *testing.T) {
	r := parseFixture(t, "original", "lg-original")
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	wantHit := ScoringWeights{"1B": 1, "2B": 2, "3B": 3, "BB": 1, "CS": -1, "CYC": 50, "GIDP": -1,
		"HBP": 1, "HR": 4, "R": 1, "RBI": 1, "SB": 4, "SO": -1, "TB": 1, "XBH": 2}
	wantPit := ScoringWeights{"BB": -1, "ER": -2, "H": -1, "HLD": 2, "IP": 3, "K": 1, "NH": 25,
		"PG": 75, "QS": 8, "SHO": 10, "SV": 8, "W": 5}
	if !reflect.DeepEqual(r.HitterScoring, wantHit) {
		t.Errorf("hitter weights = %v", r.HitterScoring)
	}
	if !reflect.DeepEqual(r.PitcherScoring, wantPit) {
		t.Errorf("pitcher weights = %v", r.PitcherScoring)
	}
	if got, want := slotNames(r.HitterSlots), "001:C 002:1B 003:2B 004:3B 005:SS 008:INF "+
		"012:OF 012:OF 012:OF 012:OF 014:UT 014:UT 014:UT"; got != want {
		t.Errorf("hitter slots = %s", got)
	}
	if got, want := slotNames(r.PitcherSlots), "017:P 017:P 017:P 017:P 017:P 017:P"; got != want {
		t.Errorf("pitcher slots = %s", got)
	}
	if r.ILSlots == nil || *r.ILSlots != 6 || r.MinorsSlots == nil || *r.MinorsSlots != 10 {
		t.Errorf("IL %v, minors %v; want 6 and 10", r.ILSlots, r.MinorsSlots)
	}
}

func TestParseLeagueRules_SecondPointsLeague(t *testing.T) {
	r := parseFixture(t, "second_points", "lg-second")
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	if want := (ScoringWeights{"1B": 0.5, "HR": 6, "BB": 0.25, "SO": -0.5}); !reflect.DeepEqual(r.HitterScoring, want) {
		t.Errorf("hitter weights = %v", r.HitterScoring)
	}
	// SV has zero points, so it is not a weight.
	if want := (ScoringWeights{"IP": 1, "K": 2, "ER": -1.5}); !reflect.DeepEqual(r.PitcherScoring, want) {
		t.Errorf("pitcher weights = %v", r.PitcherScoring)
	}
	if got, want := slotNames(r.HitterSlots), "001:C 005:SS 012:OF 012:OF 014:UT"; got != want {
		t.Errorf("hitter slots = %s", got)
	}
	if got, want := slotNames(r.PitcherSlots), "015:SP 015:SP 016:RP 017:P"; got != want {
		t.Errorf("pitcher slots = %s", got)
	}
	// Zero minors slots is a fact. It is not the same as an unknown count.
	if r.ILSlots == nil || *r.ILSlots != 2 || r.MinorsSlots == nil || *r.MinorsSlots != 0 {
		t.Errorf("IL %v, minors %v; want 2 and 0", r.ILSlots, r.MinorsSlots)
	}
}

func TestParseLeagueRules_CategoryLeagueIsNotSupported(t *testing.T) {
	r := parseFixture(t, "category", "lg-category")
	var u *UnsupportedLeagueError
	if err := r.Err(); !errors.As(err, &u) || !strings.Contains(err.Error(), "Head-to-Head (Each Category)") {
		t.Errorf("err = %v, want an UnsupportedLeagueError that names the type", err)
	}
}

// Each case changes the original league in one way. Every reason must name the
// thing that is wrong, and no case may give a weight of zero with no word.
func TestParseLeagueRules_NotSupported(t *testing.T) {
	for name, tc := range map[string]struct {
		old, new string
		want     []string
	}{
		"unknown category":       {"Holds (HLD)", "Inherited Runners Stranded (IRS)", []string{"IRS"}},
		"category of no group":   {"Holds (HLD)", "Total Bases (TB)", []string{"TB", "Pitching"}},
		"unknown scoring group":  {`"text": "Hitting"`, `"text": "Fielding"`, []string{"Fielding"}},
		"unknown slot":           {`"short": "INF"`, `"short": "MI"`, []string{"MI"}},
		"different points":       {"Doubles (2B)", "Home Runs (HR)", []string{"HR", "2", "4"}},
		"points are not numbers": {`"text": "50"`, `"text": "SP: 5, RP: 2"`, []string{"CYC", "SP: 5"}},
		"fewer active players":   {`"value": "19"`, `"value": "15"`, []string{"15", "19"}},
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.ReplaceAll(rulesFixture(t, "original"), tc.old, tc.new)
			r, err := ParseLeagueRules([]byte(body), "lg-original")
			if err != nil {
				t.Fatal(err)
			}
			rerr := r.Err()
			if rerr == nil {
				t.Fatal("the league is supported")
			}
			for _, w := range tc.want {
				if !strings.Contains(rerr.Error(), w) {
					t.Errorf("%q does not name %q", rerr, w)
				}
			}
		})
	}
}

func TestParseLeagueRules_CollectsEveryReason(t *testing.T) {
	body := strings.NewReplacer("Holds (HLD)", "Stranded (IRS)", `"short": "INF"`, `"short": "MI"`).
		Replace(rulesFixture(t, "original"))
	r, err := ParseLeagueRules([]byte(body), "lg-original")
	if err != nil || len(r.Unsupported) != 2 {
		t.Errorf("reasons = %q, err %v; want two", r.Unsupported, err)
	}
}

// An unknown category or slot that does nothing is not a reason to refuse.
func TestParseLeagueRules_UnusedUnknownsAreAllowed(t *testing.T) {
	body := strings.ReplaceAll(rulesFixture(t, "original"), "Losses (L)", "Stranded (IRS)")
	r, err := ParseLeagueRules([]byte(body), "lg-original")
	if err != nil || r.Err() != nil {
		t.Errorf("zero points: err %v, %v", err, r.Err())
	}
}

// These answers say nothing about the league, so they are errors and not
// "not supported".
func TestParseLeagueRules_UnreadableAnswers(t *testing.T) {
	good := rulesFixture(t, "original")
	for name, body := range map[string]string{
		"not json":        `<html>`,
		"refused":         `{"pageError":{"code":"WARNING_NOT_LOGGED_IN","text":"log in"},"responses":[{}]}`,
		"message refused": `{"responses":[{"pageError":{"code":"NOPE","text":"no"}}]}`,
		"no response":     `{"responses":[]}`,
		"no sections":     `{"responses":[{"data":{}}]}`,
		"no type":         strings.ReplaceAll(good, `"Scoring System"`, `"Other"`),
		"no points":       strings.ReplaceAll(good, `"label": "Points"`, `"label": "Value"`),
		"new column":      strings.ReplaceAll(good, `"label": "Points"`, `"label": "Points"}, {"label": "Scale"`),
		"no slots":        strings.ReplaceAll(good, `"label": "Max Active"`, `"label": "Most"`),
	} {
		t.Run(name, func(t *testing.T) {
			if r, err := ParseLeagueRules([]byte(body), "lg-original"); err == nil {
				t.Errorf("no error, rules %+v", r)
			}
		})
	}
}

// Measured on 2026-12-15: one request with a message for another league gave
// the rules of the league in the URL, with no error.
func TestParseLeagueRules_AnswerForAnotherLeague(t *testing.T) {
	_, err := ParseLeagueRules([]byte(rulesFixture(t, "original")), "lg-second")
	if err == nil || !strings.Contains(err.Error(), "lg-second") || !strings.Contains(err.Error(), "lg-original") {
		t.Errorf("err = %v, want one that names both leagues", err)
	}
}

// --- the client: one request, the stored copy, the refusals ---

type rulesServer struct {
	mu   sync.Mutex
	body string
	urls []string
	sent []string
}

func (s *rulesServer) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	s.urls, s.sent = append(s.urls, r.URL.String()), append(s.sent, string(b))
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(s.body))}, nil
}

func rulesClient(t *testing.T, dir, leagueID, body string) (*Client, *rulesServer) {
	t.Helper()
	// Without this, the fork would start a browser login.
	t.Setenv("FANTRAX_COOKIES", "FX_RM=test")
	srv := &rulesServer{body: body}
	return &Client{auth: &auth_client.Client{Client: http.Client{Transport: srv}}, leagueID: leagueID, cacheDir: dir}, srv
}

const refusedRules = `{"pageError":{"code":"WARNING_NOT_LOGGED_IN","text":"log in"},"responses":[]}`

var ruleReads = map[string]func(*Client) (int, error){
	"hitter slots":    func(c *Client) (int, error) { v, err := c.GetActiveSlots(); return len(v), err },
	"pitcher slots":   func(c *Client) (int, error) { v, err := c.GetPitcherSlots(); return len(v), err },
	"hitter weights":  func(c *Client) (int, error) { v, err := c.GetScoringWeights(); return len(v), err },
	"pitcher weights": func(c *Client) (int, error) { v, err := c.GetPitcherScoringWeights(); return len(v), err },
}

func storeRules(t *testing.T, dir string, r LeagueRules, age time.Duration) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"fetched_at": time.Now().Add(-age), "data": r})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fantrax-league-rules-"+r.LeagueID+".json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLeagueRules_OneRequestForAllReads(t *testing.T) {
	c, srv := rulesClient(t, t.TempDir(), "lg-original", rulesFixture(t, "original"))
	var wg sync.WaitGroup
	for name, read := range ruleReads {
		wg.Go(func() {
			if n, err := read(c); err != nil || n == 0 {
				t.Errorf("%s: %d, %v", name, n, err)
			}
		})
	}
	wg.Wait()
	if len(srv.urls) != 1 || !strings.Contains(srv.urls[0], "leagueId=lg-original") {
		t.Errorf("requests = %v, want one with the league in the URL", srv.urls)
	}
	if !strings.Contains(srv.sent[0], `"getLeagueRules"`) {
		t.Errorf("sent %s", srv.sent[0])
	}
}

func TestLeagueRules_RefusedAnswerIsAnErrorAndIsNotStored(t *testing.T) {
	for name, read := range ruleReads {
		for _, dir := range []string{"", t.TempDir()} {
			c, _ := rulesClient(t, dir, "lg-original", refusedRules)
			if n, err := read(c); err == nil || !strings.Contains(err.Error(), "lg-original") {
				t.Errorf("%s: got %d, err %v; want an error that names the league", name, n, err)
			}
			if dir != "" {
				if files, _ := os.ReadDir(dir); len(files) != 0 {
					t.Errorf("%s: stored %v", name, files)
				}
			}
		}
	}
}

func TestLeagueRules_RefusedAnswerServesAndKeepsTheLastGoodCopy(t *testing.T) {
	for name, read := range ruleReads {
		dir := t.TempDir()
		path := storeRules(t, dir, parseFixture(t, "original", "lg-original"), 30*24*time.Hour)
		before, _ := os.ReadFile(path)
		c, srv := rulesClient(t, dir, "lg-original", refusedRules)
		if n, err := read(c); err != nil || n == 0 {
			t.Errorf("%s: got %d, err %v; want the stored copy", name, n, err)
		}
		if len(srv.urls) == 0 {
			t.Errorf("%s: no request was sent for an old copy", name)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("%s: the stored copy changed", name)
		}
	}
}

func TestLeagueRules_StoredEmptyCopyIsNotServed(t *testing.T) {
	dir := t.TempDir()
	storeRules(t, dir, LeagueRules{LeagueID: "lg-original"}, time.Minute)
	c, _ := rulesClient(t, dir, "lg-original", refusedRules)
	if w, err := c.GetScoringWeights(); err == nil {
		t.Errorf("got %v and no error", w)
	}
}

func TestLeagueRules_FreshCopyNeedsNoRequest(t *testing.T) {
	dir := t.TempDir()
	storeRules(t, dir, parseFixture(t, "original", "lg-original"), time.Minute)
	c, srv := rulesClient(t, dir, "lg-original", refusedRules)
	if _, err := c.GetScoringWeights(); err != nil || len(srv.urls) != 0 {
		t.Errorf("err %v, %d requests; want none", err, len(srv.urls))
	}
}

// A league that becomes not supported must stop. Its old good copy is out of
// date, and it is not a fallback.
func TestLeagueRules_NotSupportedStopsEveryReadAndReplacesTheGoodCopy(t *testing.T) {
	for name, read := range ruleReads {
		dir := t.TempDir()
		good := parseFixture(t, "original", "lg-original")
		good.LeagueID = "lg-category"
		storeRules(t, dir, good, 30*24*time.Hour)
		for i := range 2 { // the second client reads the stored answer
			c, _ := rulesClient(t, dir, "lg-category", rulesFixture(t, "category"))
			var u *UnsupportedLeagueError
			if n, err := read(c); !errors.As(err, &u) || n != 0 {
				t.Errorf("%s, read %d: got %d, err %v", name, i+1, n, err)
			}
		}
	}
}

func TestFetchLeagueRules_CanBeCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	t.Setenv("FANTRAX_COOKIES", "FX_RM=test")
	if _, err := FetchLeagueRules(ctx, &auth_client.Client{}, "lg"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestUnsupportedLeagueError_Text(t *testing.T) {
	err := fmt.Errorf("get hitter slots: %w", LeagueRules{LeagueID: "lg", Unsupported: []string{"one", "two"}}.Err())
	if got, want := err.Error(), "get hitter slots: league lg is not supported: one; two"; got != want {
		t.Errorf("got %q", got)
	}
}
