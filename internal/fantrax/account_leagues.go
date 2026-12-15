package fantrax

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/pmurley/go-fantrax/auth_client"
)

// AccountLeague is one league on a Fantrax account.
//
// It comes from the account, not from a league. Every other call in this
// package needs a league id first, so this is the only way to find the leagues
// of a user who has not named one (rosterbot-2d8z.1).
type AccountLeague struct {
	LeagueID   string
	LeagueName string
	// TeamID is empty if Fantrax lists the league with no team for this
	// account, for example a commissioner who does not play. That shape is not
	// measured. A caller must not claim a team for such a league.
	TeamID   string
	TeamName string
	// Sport is the Fantrax sport code, for example "MLB".
	Sport string
	// Season is the Fantrax display year, for example "2027".
	Season   string
	GameType string
}

// SportMLB is the sport code Fantrax gives to a baseball league.
const SportMLB = "MLB"

// accountLeaguesRefURL is the page the Fantrax web app shows the league list
// on. Fantrax does not check it; a browser sends it, so this client does too.
const accountLeaguesRefURL = "https://www.fantrax.com/fantasy/league/all"

// httpDoer is the part of auth_client.Client that FetchAccountLeagues uses.
// The client adds the session cookie in Do.
type httpDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// FetchAccountLeagues asks Fantrax for every league of the logged-in account.
//
// It sends the `login` message with NO leagueId. Measured on 2026-12-13
// against one account: with no leagueId, the answer has a `leagues` list that
// groups the leagues by sport and season. With a leagueId (the way the fork
// sends it), the fork reads only `userInfo` from the same answer.
//
// The list had only the current season. A league from an earlier season was
// absent, although `getAllLeagues` still showed it. This was true for one
// account in December. It is not known whether a completed season stays in the
// list until the league is renewed.
//
// The request reads data only. It does not change the session.
func FetchAccountLeagues(ctx context.Context, c httpDoer) ([]AccountLeague, error) {
	payload, err := json.Marshal(auth_client.BuildFullRequest(
		[]auth_client.FantraxMessage{{Method: "login", Data: map[string]interface{}{}}},
		accountLeaguesRefURL,
	))
	if err != nil {
		return nil, fmt.Errorf("fantrax account leagues: build request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://www.fantrax.com/fxpa/req", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("fantrax account leagues: build request: %w", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fantrax account leagues: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fantrax account leagues: http status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("fantrax account leagues: read body: %w", err)
	}
	return ParseAccountLeagues(body)
}

// ParseAccountLeagues reads the answer to a `login` message that had no
// leagueId. The result keeps the order that Fantrax gave.
//
// AN EMPTY RESULT WITH A NIL ERROR MEANS THE ACCOUNT HAS NO LEAGUES. Every
// answer that does not prove that is an error: a page error, no response, no
// logged-in user, or no `leagues` key. A caller that reads one of those as
// "no leagues" disconnects a user who did nothing wrong, which is the same
// rule myTeams applies to an empty roster payload in cmd/connect.go.
//
// A baseball row with no league id is an error, because it names nothing. The
// same row in another sport is left out: RosterBot does not use it, and it must
// not hide the baseball leagues. A group with no sport could be baseball, so it
// is an error too. A row with no team id is kept, so that one league without a
// team cannot hide the others.
func ParseAccountLeagues(body []byte) ([]AccountLeague, error) {
	var doc struct {
		PageError *struct {
			Code string `json:"code"`
			Text string `json:"text"`
		} `json:"pageError"`
		Responses []struct {
			Data struct {
				UserInfo struct {
					UserID string `json:"userId"`
				} `json:"userInfo"`
				// A pointer, so that an absent key and an empty list are
				// different values.
				Leagues *[]struct {
					GameType     string `json:"gameType"`
					Season       string `json:"season"`
					Sport        string `json:"sport"`
					LeaguesTeams []struct {
						League   string `json:"league"`
						LeagueID string `json:"leagueId"`
						Team     string `json:"team"`
						TeamID   string `json:"teamId"`
					} `json:"leaguesTeams"`
				} `json:"leagues"`
			} `json:"data"`
		} `json:"responses"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("fantrax account leagues: answer is not JSON: %w", err)
	}
	if pe := doc.PageError; pe != nil && pe.Code != "" {
		return nil, fmt.Errorf("fantrax account leagues: page error %s: %s", pe.Code, pe.Text)
	}
	if len(doc.Responses) == 0 {
		return nil, fmt.Errorf("fantrax account leagues: answer has no response")
	}
	data := doc.Responses[0].Data
	if data.UserInfo.UserID == "" {
		return nil, fmt.Errorf("fantrax account leagues: the session is not logged in")
	}
	if data.Leagues == nil {
		return nil, fmt.Errorf("fantrax account leagues: answer has no leagues list")
	}
	var out []AccountLeague
	for _, group := range *data.Leagues {
		for _, lt := range group.LeaguesTeams {
			if lt.LeagueID == "" {
				if group.Sport != "" && group.Sport != SportMLB {
					continue
				}
				return nil, fmt.Errorf("fantrax account leagues: league %q has no league id", lt.League)
			}
			out = append(out, AccountLeague{
				LeagueID:   lt.LeagueID,
				LeagueName: lt.League,
				TeamID:     lt.TeamID,
				TeamName:   lt.Team,
				Sport:      group.Sport,
				Season:     group.Season,
				GameType:   group.GameType,
			})
		}
	}
	return out, nil
}

// BaseballLeagues returns the leagues that RosterBot can manage: the baseball
// leagues, in the order given.
//
// It does not check the scoring format. A league that is not a points league
// is found here and marked as not supported later, when its rules are read
// (rosterbot-2d8z.2).
func BaseballLeagues(all []AccountLeague) []AccountLeague {
	var out []AccountLeague
	for _, l := range all {
		if l.Sport == SportMLB {
			out = append(out, l)
		}
	}
	return out
}
