package sleeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLeagueParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/league/1312135439800356864" {
			t.Errorf("path = %q, want /league/1312135439800356864", r.URL.Path)
		}
		w.Write([]byte(`{
			"league_id": "1312135439800356864",
			"name": "Palm Trees & Promethazine",
			"season": "2026",
			"status": "in_season",
			"total_rosters": 12,
			"roster_positions": ["QB", "RB", "RB", "WR", "WR", "TE", "FLEX", "SUPER_FLEX", "BN"],
			"previous_league_id": "999",
			"settings": {"draft_rounds": 5}
		}`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	lg, err := c.League(t.Context(), "1312135439800356864")
	if err != nil {
		t.Fatalf("League: %v", err)
	}
	if lg.Name != "Palm Trees & Promethazine" {
		t.Errorf("Name = %q, want Palm Trees & Promethazine", lg.Name)
	}
	if lg.TotalRosters != 12 {
		t.Errorf("TotalRosters = %d, want 12", lg.TotalRosters)
	}
	if len(lg.RosterPositions) != 9 {
		t.Errorf("RosterPositions len = %d, want 9", len(lg.RosterPositions))
	}
	if lg.Settings["draft_rounds"] != 5 {
		t.Errorf("Settings[draft_rounds] = %d, want 5", lg.Settings["draft_rounds"])
	}
}

func TestLeagueErrorsOnNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	if _, err := c.League(t.Context(), "nope"); err == nil {
		t.Fatal("League: expected error on 404, got nil")
	}
}

func TestRostersParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/league/lg1/rosters" {
			t.Errorf("path = %q, want /league/lg1/rosters", r.URL.Path)
		}
		w.Write([]byte(`[
			{"roster_id": 1, "owner_id": "u1", "league_id": "lg1", "players": ["4984", "9509"], "starters": ["4984"], "reserve": [], "taxi": ["9509"]},
			{"roster_id": 2, "owner_id": "u2", "league_id": "lg1", "players": ["1234"], "starters": ["1234"]}
		]`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	rosters, err := c.Rosters(t.Context(), "lg1")
	if err != nil {
		t.Fatalf("Rosters: %v", err)
	}
	if len(rosters) != 2 {
		t.Fatalf("len(rosters) = %d, want 2", len(rosters))
	}
	if rosters[0].OwnerID != "u1" || len(rosters[0].Players) != 2 || rosters[0].Taxi[0] != "9509" {
		t.Errorf("rosters[0] = %+v, unexpected shape", rosters[0])
	}
}

func TestUsersParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/league/lg1/users" {
			t.Errorf("path = %q, want /league/lg1/users", r.URL.Path)
		}
		w.Write([]byte(`[
			{"user_id": "u1", "username": "jon", "display_name": "Jon", "metadata": {"team_name": "Palm Trees"}}
		]`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	users, err := c.Users(t.Context(), "lg1")
	if err != nil {
		t.Fatalf("Users: %v", err)
	}
	if len(users) != 1 || users[0].Metadata.TeamName != "Palm Trees" {
		t.Errorf("users = %+v, unexpected shape", users)
	}
}

func TestTradedPicksParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/league/lg1/traded_picks" {
			t.Errorf("path = %q, want /league/lg1/traded_picks", r.URL.Path)
		}
		w.Write([]byte(`[
			{"season": "2027", "round": 1, "roster_id": 3, "previous_owner_id": 3, "owner_id": 7}
		]`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	picks, err := c.TradedPicks(t.Context(), "lg1")
	if err != nil {
		t.Fatalf("TradedPicks: %v", err)
	}
	if len(picks) != 1 || picks[0].OwnerID != 7 || picks[0].Season != "2027" {
		t.Errorf("picks = %+v, unexpected shape", picks)
	}
}

func TestTransactionsParsesResponseAndWeekPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/league/lg1/transactions/3" {
			t.Errorf("path = %q, want /league/lg1/transactions/3", r.URL.Path)
		}
		w.Write([]byte(`[
			{"transaction_id": "t1", "type": "trade", "status": "complete", "roster_ids": [1, 2],
			 "adds": {"4984": 1}, "drops": {"1234": 2},
			 "draft_picks": [{"season": "2027", "round": 1, "roster_id": 1, "previous_owner_id": 1, "owner_id": 2}],
			 "waiver_budget": [{"sender": 2, "receiver": 1, "amount": 15}],
			 "created": 1723334400000}
		]`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	txns, err := c.Transactions(t.Context(), "lg1", 3)
	if err != nil {
		t.Fatalf("Transactions: %v", err)
	}
	if len(txns) != 1 || txns[0].Type != "trade" || txns[0].Adds["4984"] != 1 || len(txns[0].DraftPicks) != 1 {
		t.Errorf("txns = %+v, unexpected shape", txns)
	}
	if len(txns[0].WaiverBudget) != 1 || txns[0].WaiverBudget[0].Sender != 2 || txns[0].WaiverBudget[0].Receiver != 1 || txns[0].WaiverBudget[0].Amount != 15 {
		t.Errorf("WaiverBudget = %+v, unexpected shape", txns[0].WaiverBudget)
	}
}

func TestStateParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/state/nfl" {
			t.Errorf("path = %q, want /state/nfl", r.URL.Path)
		}
		w.Write([]byte(`{"week": 1, "season": "2026", "season_type": "pre", "leg": 1}`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	st, err := c.State(t.Context())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if st.Week != 1 || st.SeasonType != "pre" {
		t.Errorf("state = %+v, unexpected shape", st)
	}
}

func TestPlayersNFLParsesResponseAndCaches(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/players/nfl" {
			t.Errorf("path = %q, want /players/nfl", r.URL.Path)
		}
		w.Write([]byte(`{
			"4984": {"player_id": "4984", "first_name": "Josh", "last_name": "Allen", "position": "QB", "team": "BUF", "fantasy_positions": ["QB"], "search_rank": 42}
		}`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	c.CacheDir = t.TempDir()

	players, err := c.PlayersNFL(t.Context())
	if err != nil {
		t.Fatalf("PlayersNFL: %v", err)
	}
	if p, ok := players["4984"]; !ok || p.LastName != "Allen" || p.SearchRank != 42 {
		t.Errorf("players[4984] = %+v, ok=%v, unexpected shape", p, ok)
	}

	// Second call within TTL must hit the cache, never the server.
	if _, err := c.PlayersNFL(t.Context()); err != nil {
		t.Fatalf("PlayersNFL (cached): %v", err)
	}
	if calls != 1 {
		t.Errorf("server calls = %d, want 1 (second call should be cached)", calls)
	}
}

// The fresh read must leave the shared entry alone in both directions: it must
// not be served from it, and must not write to it, because football-offers
// reads that entry hourly and its 24-hour lifetime is that job's to spend.
func TestPlayersNFLFreshNeitherReadsNorWritesTheCache(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = fmt.Fprintf(w, `{"1": {"player_id": "1", "last_name": "Fetch%d"}}`, calls)
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	c := NewClient()
	c.CacheDir = t.TempDir()
	read := func(name string, f func(context.Context) (map[string]Player, error), want string) {
		t.Helper()
		got, err := f(t.Context())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got["1"].LastName != want {
			t.Errorf("%s = %q, want %q", name, got["1"].LastName, want)
		}
	}
	read("cached read fills the entry", c.PlayersNFL, "Fetch1")
	read("fresh read ignores the entry", c.PlayersNFLFresh, "Fetch2")
	read("cached read still serves the first fetch", c.PlayersNFL, "Fetch1")
}

func TestUserByNameParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/jnixon" {
			t.Errorf("path = %q, want /user/jnixon", r.URL.Path)
		}
		w.Write([]byte(`{"user_id":"456","username":"jnixon","display_name":"Jon"}`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	u, err := NewClient().UserByName(t.Context(), "jnixon")
	if err != nil {
		t.Fatalf("UserByName: %v", err)
	}
	if u.UserID != "456" {
		t.Errorf("UserID = %q, want 456", u.UserID)
	}
	if u.DisplayName != "Jon" {
		t.Errorf("DisplayName = %q, want Jon", u.DisplayName)
	}
}

// Sleeper answers an unknown username with a 200 and a literal `null` body
// rather than a 404, so the status check in get() lets it through and the
// decode succeeds into a zero User. An empty UserID is therefore the only
// reliable signal, and it must not be reported as success — a caller would
// go on to request leagues for the empty string.
func TestUserByNameUnknownUsernameIsNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`null`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	if _, err := NewClient().UserByName(t.Context(), "nobody"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("err = %v, want ErrUserNotFound", err)
	}
}

// The 404 spelling of the same outcome, in case Sleeper changes its mind.
func TestUserByNameNotFoundStatusIsAlsoNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	if _, err := NewClient().UserByName(t.Context(), "nobody"); err == nil {
		t.Error("err = nil, want an error for a 404")
	}
}

func TestLeaguesForUserParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/456/leagues/nfl/2026" {
			t.Errorf("path = %q, want /user/456/leagues/nfl/2026", r.URL.Path)
		}
		w.Write([]byte(`[
			{"league_id":"1","name":"Dynasty","season":"2026","total_rosters":12},
			{"league_id":"2","name":"Redraft","season":"2026","total_rosters":10}
		]`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	ls, err := NewClient().LeaguesForUser(t.Context(), "456", "nfl", "2026")
	if err != nil {
		t.Fatalf("LeaguesForUser: %v", err)
	}
	if len(ls) != 2 {
		t.Fatalf("len = %d, want 2", len(ls))
	}
	if ls[0].Name != "Dynasty" {
		t.Errorf("Name = %q, want Dynasty", ls[0].Name)
	}
	if ls[1].TotalRosters != 10 {
		t.Errorf("TotalRosters = %d, want 10", ls[1].TotalRosters)
	}
}

// A username with a space must not escape the path and address a different
// endpoint. It is a space rather than a slash because a slash is now refused
// outright before the URL is ever built — see the traversal test below — but
// every other character still has to survive the trip verbatim.
func TestUserByNameEscapesUsername(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		w.Write([]byte(`{"user_id":"1"}`))
	}))
	defer srv.Close()
	orig := baseURL
	baseURL = srv.URL
	defer func() { baseURL = orig }()

	if _, err := NewClient().UserByName(t.Context(), "a b"); err != nil {
		t.Fatalf("UserByName: %v", err)
	}
	if gotPath != "/user/a%20b" {
		t.Errorf("path = %q, want /user/a%%20b", gotPath)
	}
}

// A cache key becomes a FILE PATH: internal/cache resolves it as
// <root>/<key>.json, so an argument carrying a path separator reads and writes
// outside the cache root. In Lambda that root is /tmp/sleeper-cache and the
// username arrives from a tenant's query string, which made
// "/../../../../../../tmp/pwned" resolve to /tmp/pwned.json. The read half runs
// unconditionally, before any fetch, so merely calling this was enough.
//
// The handler validates too, but this package must refuse on its own — it is a
// public leaf and the next caller will not know the rule.
func TestUserByNameRejectsPathTraversal(t *testing.T) {
	srv, hits := countingServer(t, `{"user_id":"1","username":"x"}`)
	defer srv.Close()

	outside := t.TempDir()
	c := NewClient()
	c.CacheDir = filepath.Join(outside, "cache")

	for _, username := range []string{"../pwned", "a/b", `a\b`, "/../../pwned"} {
		if _, err := c.UserByName(t.Context(), username); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("UserByName(%q) = %v, want ErrInvalidArgument", username, err)
		}
	}
	assertNoEscape(t, outside, *hits)
}

func TestLeaguesForUserRejectsPathTraversal(t *testing.T) {
	srv, hits := countingServer(t, `[]`)
	defer srv.Close()

	outside := t.TempDir()
	c := NewClient()
	c.CacheDir = filepath.Join(outside, "cache")

	// Every argument is joined into the key, so every one of them is a way out.
	for _, args := range [][3]string{
		{"../pwned", "nfl", "2026"},
		{"456", "../pwned", "2026"},
		{"456", "nfl", "../pwned"},
	} {
		if _, err := c.LeaguesForUser(t.Context(), args[0], args[1], args[2]); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("LeaguesForUser%v = %v, want ErrInvalidArgument", args, err)
		}
	}
	assertNoEscape(t, outside, *hits)
}

// countingServer stands in for Sleeper and counts requests, so a rejected
// argument can be shown to cost no upstream call at all.
func countingServer(t *testing.T, body string) (*httptest.Server, *int) {
	t.Helper()
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(body))
	}))
	orig := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = orig })
	return srv, &hits
}

func assertNoEscape(t *testing.T, outside string, hits int) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(outside, "pwned.json")); err == nil {
		t.Error("a cache entry was written OUTSIDE the cache root: the key is a file path, " +
			"so a separator in an argument escapes it")
	}
	if hits != 0 {
		t.Errorf("upstream was called %d times for a rejected argument, want 0", hits)
	}
}

func TestTransaction_DecodesCreatorAndConsenters(t *testing.T) {
	const body = `{"transaction_id":"t1","type":"trade","status":"pending",
	  "roster_ids":[3,7],"creator":"738883211463155712","consenter_ids":[3],
	  "adds":{"4984":3},"drops":{"9509":7},"created":1758400000000}`
	var txn Transaction
	if err := json.Unmarshal([]byte(body), &txn); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if txn.Creator != "738883211463155712" {
		t.Errorf("Creator = %q, want the proposer's user id", txn.Creator)
	}
	if len(txn.ConsenterIDs) != 1 || txn.ConsenterIDs[0] != 3 {
		t.Errorf("ConsenterIDs = %v, want [3]", txn.ConsenterIDs)
	}
}

func TestTransaction_ExpiresAtReadsEpochSeconds(t *testing.T) {
	const body = `{"transaction_id":"t1","type":"trade","status":"proposed",
	  "created":1788371562251,"settings":{"expires_at":1788630762}}`
	var txn Transaction
	if err := json.Unmarshal([]byte(body), &txn); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got, ok := txn.ExpiresAt()
	if !ok {
		t.Fatalf("ExpiresAt: want ok")
	}
	if got.Unix() != 1788630762 {
		t.Errorf("ExpiresAt = %v (unix %d), want unix 1788630762 — settings.expires_at is SECONDS, not millis", got, got.Unix())
	}
	if got.Location() != time.UTC {
		t.Errorf("ExpiresAt location = %v, want UTC", got.Location())
	}
}

func TestTransaction_ExpiresAtAbsentOrMalformedIsNoExpiry(t *testing.T) {
	for name, body := range map[string]string{
		"no settings":    `{"transaction_id":"t1"}`,
		"other settings": `{"transaction_id":"t1","settings":{"waiver_bid":35,"seq":2}}`,
		"string value":   `{"transaction_id":"t1","settings":{"expires_at":"soon"}}`,
		"zero":           `{"transaction_id":"t1","settings":{"expires_at":0}}`,
	} {
		var txn Transaction
		if err := json.Unmarshal([]byte(body), &txn); err != nil {
			t.Fatalf("%s: unmarshal: %v", name, err)
		}
		if _, ok := txn.ExpiresAt(); ok {
			t.Errorf("%s: ExpiresAt reported an expiry from %s", name, body)
		}
	}
}

func TestPlayer_DecodesDepthChartAndNullOrder(t *testing.T) {
	var starter, bench Player
	if err := json.Unmarshal([]byte(`{"player_id":"1","position":"QB","team":"MIN","depth_chart_position":"QB","depth_chart_order":1}`), &starter); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"player_id":"2","position":"WR","team":"FA","depth_chart_position":null,"depth_chart_order":null}`), &bench); err != nil {
		t.Fatal(err)
	}
	if starter.DepthChartPosition != "QB" || starter.DepthChartOrder == nil || *starter.DepthChartOrder != 1 {
		t.Errorf("starter = %+v", starter)
	}
	if bench.DepthChartPosition != "" || bench.DepthChartOrder != nil {
		t.Errorf("null order must decode to nil, got %+v", bench)
	}
}

// The pickups detector's completion-time rule (DetectDrops) is only as good
// as this one struct tag: nothing else in the tree decodes `status_updated`
// from real JSON, and the dynasty fixtures set the field directly. A typo in
// the tag would make every row read StatusUpdated == 0, fall back to Created,
// and silently restore the 42% waiver-drop loss with every test green
// (fix-wave re-review, 2026-09-30).
func TestTransaction_DecodesStatusUpdatedAndZeroWhenAbsent(t *testing.T) {
	const withField = `{"transaction_id":"w1","type":"waiver","status":"complete",
	  "created":1759212660000,"status_updated":1759222200000,"drops":{"9509":7}}`
	var txn Transaction
	if err := json.Unmarshal([]byte(withField), &txn); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if txn.StatusUpdated != 1759222200000 {
		t.Errorf("StatusUpdated = %d, want 1759222200000 decoded from \"status_updated\"", txn.StatusUpdated)
	}
	if txn.Created != 1759212660000 {
		t.Errorf("Created = %d, want 1759212660000", txn.Created)
	}

	const without = `{"transaction_id":"f1","type":"free_agent","status":"complete","created":1759212660000}`
	var bare Transaction
	if err := json.Unmarshal([]byte(without), &bare); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if bare.StatusUpdated != 0 {
		t.Errorf("StatusUpdated = %d for a row without the field, want 0 (the Created fallback)", bare.StatusUpdated)
	}
}

func TestTransaction_CompletedMillisIsStatusUpdatedThenCreated(t *testing.T) {
	both := Transaction{Created: 1_000, StatusUpdated: 5_000}
	if got := both.CompletedMillis(); got != 5_000 {
		t.Errorf("CompletedMillis = %d, want status_updated (5000)", got)
	}
	createdOnly := Transaction{Created: 1_000}
	if got := createdOnly.CompletedMillis(); got != 1_000 {
		t.Errorf("CompletedMillis = %d, want the Created fallback (1000)", got)
	}
	if got := (Transaction{}).CompletedMillis(); got != 0 {
		t.Errorf("CompletedMillis = %d for a row with no timestamps, want 0 (unknown)", got)
	}
}

func TestRoster_DecodesCoOwners(t *testing.T) {
	const body = `[{"roster_id":3,"owner_id":"u1","co_owners":["u2","u3"],"players":[]},{"roster_id":4,"owner_id":"u9","co_owners":null}]`
	var rosters []Roster
	if err := json.Unmarshal([]byte(body), &rosters); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(rosters[0].CoOwners) != 2 || rosters[0].CoOwners[1] != "u3" {
		t.Errorf("CoOwners = %v, want [u2 u3] decoded from \"co_owners\"", rosters[0].CoOwners)
	}
	if rosters[1].CoOwners != nil {
		t.Errorf("CoOwners = %v for a null co_owners, want nil", rosters[1].CoOwners)
	}
}
