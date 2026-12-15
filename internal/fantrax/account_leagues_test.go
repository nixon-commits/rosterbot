package fantrax

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// loginLeaguesBody is the shape Fantrax answered on 2026-12-13 for a `login`
// message sent with NO leagueId (rosterbot-2d8z.1). Ids and names are invented;
// the structure is the measured one. A second group and a second league are
// added by hand: the measured account had one league, so the plural shape is
// an inference from the array types, not a measurement.
const loginLeaguesBody = `{"responses":[{"data":{
  "numLeagues": 3,
  "userInfo": {"userId": "u1"},
  "leagues": [
    {"gameType":"Commissioner","season":"2027","sport":"MLB","sportId":"001",
     "leaguesTeams":[
       {"league":"Dynasty One","leagueId":"lg1","memInfoId":"m1","team":"Balk","teamId":"tm1","teamLogo":"x"},
       {"league":"Dynasty Two","leagueId":"lg2","memInfoId":"m2","team":"Bunt","teamId":"tm2"}
     ]},
    {"gameType":"Commissioner","season":"2026","sport":"NFL","sportId":"002",
     "leaguesTeams":[
       {"league":"Football","leagueId":"lg3","team":"Punt","teamId":"tm3"}
     ]}
  ]}}]}`

func TestParseAccountLeaguesReturnsEveryLeagueWithItsTeam(t *testing.T) {
	got, err := ParseAccountLeagues([]byte(loginLeaguesBody))
	if err != nil {
		t.Fatalf("ParseAccountLeagues: %v", err)
	}
	want := []AccountLeague{
		{LeagueID: "lg1", LeagueName: "Dynasty One", TeamID: "tm1", TeamName: "Balk", Sport: "MLB", Season: "2027", GameType: "Commissioner"},
		{LeagueID: "lg2", LeagueName: "Dynasty Two", TeamID: "tm2", TeamName: "Bunt", Sport: "MLB", Season: "2027", GameType: "Commissioner"},
		{LeagueID: "lg3", LeagueName: "Football", TeamID: "tm3", TeamName: "Punt", Sport: "NFL", Season: "2026", GameType: "Commissioner"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d leagues, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("league %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestBaseballLeaguesKeepsOnlyMLB(t *testing.T) {
	all, err := ParseAccountLeagues([]byte(loginLeaguesBody))
	if err != nil {
		t.Fatal(err)
	}
	got := BaseballLeagues(all)
	if len(got) != 2 || got[0].LeagueID != "lg1" || got[1].LeagueID != "lg2" {
		t.Fatalf("BaseballLeagues = %+v, want lg1 and lg2", got)
	}
}

// An account with no leagues is an ordinary answer, not a failure: the caller
// must be able to tell "owns nothing" from "could not determine".
func TestParseAccountLeaguesEmptyListIsNotAnError(t *testing.T) {
	got, err := ParseAccountLeagues([]byte(`{"responses":[{"data":{"userInfo":{"userId":"u1"},"leagues":[]}}]}`))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %+v, %v; want empty, nil", got, err)
	}
}

// The three "could not determine" answers must be errors. Reading any of them
// as "owns no leagues" would disconnect a legitimate user.
func TestParseAccountLeaguesRefusesAnswersThatProveNothing(t *testing.T) {
	cases := map[string]string{
		"page error":         `{"pageError":{"code":"WARNING_NOT_LOGGED_IN","text":"x"},"responses":[]}`,
		"no responses":       `{"responses":[]}`,
		"not logged in":      `{"responses":[{"data":{"userInfo":{},"leagues":[]}}]}`,
		"leagues key absent": `{"responses":[{"data":{"userInfo":{"userId":"u1"}}}]}`,
		"not json":           `<html>`,
	}
	for name, body := range cases {
		if got, err := ParseAccountLeagues([]byte(body)); err == nil {
			t.Errorf("%s: got %+v with no error", name, got)
		}
	}
}

// A row with no league id names nothing. Dropping it silently would hide a
// Fantrax shape change, so the whole parse fails.
func TestParseAccountLeaguesRefusesARowWithoutALeagueID(t *testing.T) {
	body := strings.Replace(loginLeaguesBody, `"leagueId":"lg2"`, `"leagueId":""`, 1)
	if _, err := ParseAccountLeagues([]byte(body)); err == nil {
		t.Fatal("want an error for a league row with an empty league id")
	}
}

// RosterBot uses baseball rows only. A bad football row must not cost the user
// their baseball leagues. A group with no sport could be baseball, so it fails.
func TestParseAccountLeaguesIgnoresABadRowOfAnotherSport(t *testing.T) {
	body := strings.Replace(loginLeaguesBody, `"leagueId":"lg3"`, `"leagueId":""`, 1)
	got, err := ParseAccountLeagues([]byte(body))
	if err != nil || len(got) != 2 || got[0].LeagueID != "lg1" || got[1].LeagueID != "lg2" {
		t.Errorf("got %+v, %v; want lg1 and lg2", got, err)
	}
	body = strings.Replace(body, `"sport":"NFL"`, `"sport":""`, 1)
	if got, err := ParseAccountLeagues([]byte(body)); err == nil {
		t.Errorf("no sport and no league id: got %+v with no error", got)
	}
}

// A commissioner can run a league and have no team in it. How Fantrax lists
// that league is not measured. If it lists it with no team id, the row must
// not hide the leagues that do have a team.
func TestParseAccountLeaguesKeepsALeagueWithNoTeam(t *testing.T) {
	for name, repl := range map[string]string{"empty": `"teamId":""`, "absent": `"x":""`} {
		body := strings.Replace(loginLeaguesBody, `"teamId":"tm2"`, repl, 1)
		got, err := ParseAccountLeagues([]byte(body))
		if err != nil || len(got) != 3 {
			t.Fatalf("%s: got %+v, %v; want all 3 leagues", name, got, err)
		}
		if got[0].TeamID != "tm1" || got[1].LeagueID != "lg2" || got[1].TeamID != "" {
			t.Errorf("%s: got %+v, want lg2 with no team", name, got)
		}
	}
}

type stubDoer struct {
	req  *http.Request
	body string
	code int
}

func (s *stubDoer) Do(req *http.Request) (*http.Response, error) {
	s.req = req
	return &http.Response{StatusCode: s.code, Body: io.NopCloser(strings.NewReader(s.body))}, nil
}

// The request must carry NO leagueId. With one, Fantrax answers for that
// league and the caller would have to know a league before it could find any.
func TestFetchAccountLeaguesSendsLoginWithoutALeague(t *testing.T) {
	stub := &stubDoer{body: loginLeaguesBody, code: http.StatusOK}
	got, err := FetchAccountLeagues(context.Background(), stub)
	if err != nil || len(got) != 3 {
		t.Fatalf("got %d leagues, %v; want 3, nil", len(got), err)
	}
	if q := stub.req.URL.RawQuery; q != "" {
		t.Errorf("request query = %q, want none", q)
	}
	sent, _ := io.ReadAll(stub.req.Body)
	if !strings.Contains(string(sent), `"method":"login"`) || strings.Contains(string(sent), "leagueId") {
		t.Errorf("request body = %s", sent)
	}
}

func TestFetchAccountLeaguesRefusesANon200(t *testing.T) {
	if _, err := FetchAccountLeagues(context.Background(), &stubDoer{body: loginLeaguesBody, code: http.StatusBadGateway}); err == nil {
		t.Fatal("want an error for http 502")
	}
}
