package lineupapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// leagueRoutes are the four routes that take league_id.
var leagueRoutes = []string{"/v1/lineup/today", "/v1/lineup/preview", "/v1/roster/values", "/v1/pool/available"}

// blobsNamed holds every key that the four routes read, and each body names
// its owner, so a body from the wrong league is visible.
func blobsNamed(owner, team string) memBlobs {
	b := []byte(`{"from":"` + owner + `"}`)
	return memBlobs{TodayKey: b, PreviewKey: b, AvailablePoolKey: b, team: b}
}

// recordingLeagues records each request for the stores of another league.
type recordingLeagues struct {
	view  LeagueView
	err   error
	calls []string
}

func (l *recordingLeagues) ForLeague(_ context.Context, uid UserID, league string) (LeagueView, error) {
	l.calls = append(l.calls, string(uid)+"|"+league)
	return l.view, l.err
}

func fullLeagueView(owner, team string) LeagueView {
	b := blobsNamed(owner, team)
	return LeagueView{Lineups: b, AvailablePool: b, RosterValues: b}
}

type leagueFixture struct {
	h       http.Handler
	users   *FileUserStore
	leagues *recordingLeagues
	secret  []byte
}

func newLeagueFixture(t *testing.T) *leagueFixture {
	t.Helper()
	users := NewFileUserStore(t.TempDir())
	for _, u := range []*User{
		{ID: "alice", Email: "a@e.test", Role: RoleMember, Status: UserActive, TeamID: "a1",
			Memberships: []Membership{
				{Platform: PlatformFantrax, LeagueID: "orig", TeamID: "a1"},
				{Platform: PlatformFantrax, LeagueID: "lg2", TeamID: "a2"},
				{Platform: PlatformSleeper, LeagueID: "sleeper1", TeamID: "s1"},
			}},
		{ID: "bob", Email: "b@e.test", Role: RoleMember, Status: UserActive, TeamID: "b1",
			Memberships: []Membership{{Platform: PlatformFantrax, LeagueID: "lg3", TeamID: "b3"}}},
	} {
		if err := users.CreateUser(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	orig := blobsNamed("original", "a1")
	f := &leagueFixture{users: users, secret: []byte("s"),
		leagues: &recordingLeagues{view: fullLeagueView("other", "a2")}}
	f.h = Handler(Config{Token: "tok", Users: users, Enrollments: users, SessionSecret: f.secret,
		WebAuthn: testWebAuthn(t), DefaultTenant: "alice",
		Lineups: orig, AvailablePool: orig, RosterValues: orig, Leagues: f.leagues})
	return f
}

func (f *leagueFixture) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, signedReq(t, f.secret, http.MethodGet, path, "alice", 0))
	return rec
}

// No parameter, and the id of the original league, give the same answer as
// before the parameter existed, and no store of another league is opened.
func TestLeagueRoutes_OriginalLeague(t *testing.T) {
	f := newLeagueFixture(t)
	for _, route := range leagueRoutes {
		for _, q := range []string{"", "?league_id=orig"} {
			rec := f.get(t, route+q)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"original"`) {
				t.Errorf("%s%s = %d %s", route, q, rec.Code, rec.Body)
			}
		}
	}
	if len(f.leagues.calls) != 0 {
		t.Errorf("stores of another league were opened: %v", f.leagues.calls)
	}
}

func TestLeagueRoutes_AnotherLeagueOfTheCaller(t *testing.T) {
	f := newLeagueFixture(t)
	for _, route := range leagueRoutes {
		rec := f.get(t, route+"?league_id=lg2")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"other"`) {
			t.Errorf("%s = %d %s", route, rec.Code, rec.Body)
		}
	}
	for _, c := range f.leagues.calls {
		if c != "alice|lg2" {
			t.Errorf("store call %q, want alice|lg2", c)
		}
	}
}

// A league with no data answers 404. It must never show the data of the
// original league under the name of another one.
func TestLeagueRoutes_NoDataYetIsNotTheOriginalLeague(t *testing.T) {
	f := newLeagueFixture(t)
	f.leagues.view = LeagueView{Lineups: memBlobs{}, AvailablePool: memBlobs{}, RosterValues: memBlobs{}}
	for _, route := range leagueRoutes {
		rec := f.get(t, route+"?league_id=lg2")
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "original") {
			t.Errorf("%s = %d %s, want 404", route, rec.Code, rec.Body)
		}
	}
}

// The check comes before the store, because the id becomes part of an S3 key.
func TestLeagueRoutes_RefusesALeagueOfSomebodyElse(t *testing.T) {
	f := newLeagueFixture(t)
	for q, want := range map[string]int{
		"?league_id=lg3":                http.StatusForbidden, // bob's
		"?league_id=unknown":            http.StatusForbidden,
		"?league_id=sleeper1":           http.StatusForbidden, // not a Fantrax league
		"?league_id=lg2%2Fuser%3Dbob":   http.StatusForbidden,
		"?league_id=":                   http.StatusBadRequest,
		"?league_id=orig&league_id=lg3": http.StatusBadRequest,
	} {
		for _, route := range leagueRoutes {
			if rec := f.get(t, route+q); rec.Code != want {
				t.Errorf("%s%s = %d %s, want %d", route, q, rec.Code, rec.Body, want)
			}
		}
	}
	if len(f.leagues.calls) != 0 {
		t.Errorf("a refused league reached the stores: %v", f.leagues.calls)
	}
}

// The bearer token is the operator's, as in teamIDFor.
func TestLeagueRoutes_BearerUsesTheDefaultTenant(t *testing.T) {
	f := newLeagueFixture(t)
	for q, want := range map[string]int{"?league_id=lg2": http.StatusOK, "?league_id=lg3": http.StatusForbidden} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/roster/values"+q, nil)
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s = %d %s, want %d", q, rec.Code, rec.Body, want)
		}
	}
}

// No failure is softened into the data of the original league.
func TestLeagueRoutes_FailuresNeverServeTheOriginalLeague(t *testing.T) {
	orig := blobsNamed("original", "a1")
	base := Config{Lineups: orig, AvailablePool: orig, RosterValues: orig,
		Users: newLeagueFixture(t).users, Leagues: &recordingLeagues{view: fullLeagueView("other", "a2")}}
	noDir, down, noLeagues, broken := base, base, base, base
	noDir.Users = nil
	down.Users = failingUsers{}
	noLeagues.Leagues = nil
	broken.Leagues = &recordingLeagues{err: errors.New("no aws")}
	for name, c := range map[string]struct {
		cfg  Config
		want int
	}{
		"no user directory":   {noDir, http.StatusNotImplemented},
		"user directory down": {down, http.StatusBadGateway},
		"no league stores":    {noLeagues, http.StatusNotImplemented},
		"league stores fail":  {broken, http.StatusServiceUnavailable},
	} {
		for _, h := range []http.HandlerFunc{c.cfg.handleLineup, c.cfg.handleLineupPreview,
			c.cfg.handleRosterValues, c.cfg.handleAvailablePool} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x?league_id=lg2", nil)
			req = req.WithContext(withCaller(req.Context(), Caller{UserID: "alice"}))
			rec := httptest.NewRecorder()
			h(rec, req)
			if rec.Code != c.want || strings.Contains(rec.Body.String(), "original") {
				t.Errorf("%s = %d %s, want %d", name, rec.Code, rec.Body, c.want)
			}
		}
	}
}

func (f *leagueFixture) setPrefs(t *testing.T, league, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := signedReq(t, f.secret, http.MethodPost, "/v1/memberships/fantrax/"+league+"/preferences", "alice", 0)
	req.Body = http.NoBody
	if body != "" {
		req.Body = io.NopCloser(strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

// One choice changes one league, in the store, for the right user.
func TestLeaguePreferences_ChangesOneLeagueOnly(t *testing.T) {
	f := newLeagueFixture(t)
	state := func() [2]bool {
		u, _, err := f.users.GetUser(context.Background(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		// Code from before memberships reads User.AutoApply after a revert.
		if u.AutoApply != u.OriginalAutoApply() {
			t.Error("User.AutoApply and the original membership disagree")
		}
		return [2]bool{u.OriginalAutoApply(), u.autoApplyIn(u.Memberships[1])}
	}
	for _, step := range []struct {
		league, body string
		want         [2]bool
	}{
		{"lg2", `{"auto_apply":true}`, [2]bool{false, true}},
		{"orig", `{"auto_apply":true}`, [2]bool{true, true}},
		{"lg2", `{"auto_apply":false}`, [2]bool{true, false}},
		{"orig", `{"auto_apply":false}`, [2]bool{false, false}},
	} {
		rec := f.setPrefs(t, step.league, step.body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"memberships":[`) {
			t.Fatalf("%s %s = %d %s", step.league, step.body, rec.Code, rec.Body)
		}
		if got := state(); got != step.want {
			t.Errorf("after %s %s: original, lg2 = %v, want %v", step.league, step.body, got, step.want)
		}
	}
	u, _, _ := f.users.GetUser(context.Background(), "alice")
	if !u.Memberships[0].ConsentRecorded || !u.Memberships[1].ConsentRecorded {
		t.Error("the choice is not recorded as the user's decision")
	}
}

func TestLeaguePreferences_Refusals(t *testing.T) {
	f := newLeagueFixture(t)
	for _, c := range []struct {
		league, body string
		want         int
	}{
		{"lg3", `{"auto_apply":true}`, http.StatusNotFound}, // bob's
		{"sleeper1", `{"auto_apply":true}`, http.StatusNotFound},
		{"lg2", `{}`, http.StatusBadRequest},
		{"lg2", `{"auto_apply":null}`, http.StatusBadRequest},
		{"lg2", `nope`, http.StatusBadRequest},
	} {
		if rec := f.setPrefs(t, c.league, c.body); rec.Code != c.want {
			t.Errorf("%s %s = %d %s, want %d", c.league, c.body, rec.Code, rec.Body, c.want)
		}
	}
	// The token names no person, so it cannot give that person's consent.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/v1/memberships/fantrax/lg2/preferences", strings.NewReader(`{"auto_apply":true}`))
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("bearer = %d, want 403", rec.Code)
	}
	for _, id := range []UserID{"alice", "bob"} {
		u, _, _ := f.users.GetUser(context.Background(), id)
		for _, m := range u.Memberships {
			if m.AutoApply {
				t.Errorf("a refused request turned consent on for %s in %s", id, m.LeagueID)
			}
		}
	}
}
