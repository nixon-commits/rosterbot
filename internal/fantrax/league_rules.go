package fantrax

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nixon-commits/rosterbot/internal/cache"
	"github.com/nixon-commits/rosterbot/internal/scoring"
	"github.com/pmurley/go-fantrax/auth_client"
)

// supportedScoringSystem is the one league type that RosterBot manages. It is
// the value that Fantrax gave for the original league on 2026-12-15. The names
// of the other types are not known here, so each other value is refused.
const supportedScoringSystem = "Head-to-Head Points"

// leagueRulesTimeout bounds one attempt. The Fantrax client has no timeout.
const leagueRulesTimeout = 60 * time.Second

// LeagueRules is what one league says about scoring and roster slots. It is
// the one source of both for every command (rosterbot-2d8z.2).
//
// The games-started limits are not here. Fantrax scales them for each period,
// so GetGSLimits reads them for one team and one period.
type LeagueRules struct {
	LeagueID       string         `json:"league_id"`
	HitterScoring  ScoringWeights `json:"hitter_scoring,omitempty"`
	PitcherScoring ScoringWeights `json:"pitcher_scoring,omitempty"`
	HitterSlots    []Slot         `json:"hitter_slots,omitempty"`
	PitcherSlots   []Slot         `json:"pitcher_slots,omitempty"`

	// ILSlots and MinorsSlots are nil if the answer does not give the count.
	// Zero is a real count: the league has no such slots.
	ILSlots     *int `json:"il_slots,omitempty"`
	MinorsSlots *int `json:"minors_slots,omitempty"`

	// Unsupported holds every reason why RosterBot cannot manage this league.
	// With a reason here, the fields above can be incomplete. Call Err first.
	Unsupported []string `json:"unsupported,omitempty"`
}

// UnsupportedLeagueError says that the rules were read, and that RosterBot
// cannot manage the league. A league whose rules could not be read gives a
// different error.
type UnsupportedLeagueError struct {
	LeagueID string
	Reasons  []string
}

func (e *UnsupportedLeagueError) Error() string {
	return fmt.Sprintf("league %s is not supported: %s", e.LeagueID, strings.Join(e.Reasons, "; "))
}

// Err gives an UnsupportedLeagueError if the league is not supported.
func (r LeagueRules) Err() error {
	if len(r.Unsupported) == 0 {
		return nil
	}
	return &UnsupportedLeagueError{LeagueID: r.LeagueID, Reasons: r.Unsupported}
}

// usable says if this is a real answer. "Not supported" is one. Empty rules
// are not: they give each player zero points and leave no slot to fill.
func (r LeagueRules) usable() bool {
	return len(r.Unsupported) > 0 || len(r.HitterScoring) > 0 && len(r.PitcherScoring) > 0 &&
		len(r.HitterSlots) > 0 && len(r.PitcherSlots) > 0
}

// GetLeagueRules reads the rules of the client's league, one time for each
// client. A league that is not supported gives an error, so no caller can use
// its rules by accident.
//
// If Fantrax does not give the rules, the last good copy of the same league is
// used at any age, with the stale-cache report. With no copy, it is an error.
// There are no default rules.
//
// The copy is fresh for todayTTL only, so each scheduled run sees a change that
// a commissioner made.
func (c *Client) GetLeagueRules() (LeagueRules, error) {
	// The lock spans the request. The four getters below run concurrently in
	// lineuprun.LoadInputs, and they must send one request and not four.
	c.rulesMu.Lock()
	defer c.rulesMu.Unlock()
	if c.rulesMemo == nil {
		r, err := c.loadLeagueRules()
		if err != nil {
			return LeagueRules{}, fmt.Errorf("rules of league %s: %w", c.leagueID, err)
		}
		c.rulesMemo = &r
	}
	if err := c.rulesMemo.Err(); err != nil {
		return LeagueRules{}, err
	}
	return *c.rulesMemo, nil
}

func (c *Client) loadLeagueRules() (LeagueRules, error) {
	fetch := func() (LeagueRules, error) {
		body, err := withRetry("getLeagueRules", fantraxBackoff, func() ([]byte, error) {
			ctx, cancel := context.WithTimeout(context.Background(), leagueRulesTimeout)
			defer cancel()
			return requestLeagueRules(ctx, c.auth, c.leagueID)
		})
		if err != nil {
			return LeagueRules{}, err
		}
		return ParseLeagueRules(body, c.leagueID)
	}
	if c.cacheDir == "" {
		return fetch()
	}
	return cache.New[LeagueRules](c.cacheDir, tierToday.duration()).
		GetKeepLast(cache.Key(keyLeagueRules, c.leagueID), LeagueRules.usable, fetch)
}

// GetActiveSlots returns the active hitter slots of the league, the specific
// positions first and the utility slots last.
func (c *Client) GetActiveSlots() ([]Slot, error) {
	r, err := c.GetLeagueRules()
	return slices.Clone(r.HitterSlots), err
}

// GetPitcherSlots returns the active pitcher slots of the league, the specific
// roles first.
func (c *Client) GetPitcherSlots() ([]Slot, error) {
	r, err := c.GetLeagueRules()
	return slices.Clone(r.PitcherSlots), err
}

// GetScoringWeights returns the points for each hitting category, by its short
// name.
func (c *Client) GetScoringWeights() (ScoringWeights, error) {
	r, err := c.GetLeagueRules()
	return r.HitterScoring, err
}

// GetPitcherScoringWeights returns the points for each pitching category, by
// its short name.
func (c *Client) GetPitcherScoringWeights() (ScoringWeights, error) {
	r, err := c.GetLeagueRules()
	return r.PitcherScoring, err
}

// FetchLeagueRules reads the rules of one league with one request, and ctx
// bounds it. It reads data only. Connect uses it for each league of an account.
// A league that is not supported is not an error here: see LeagueRules.Err.
func FetchLeagueRules(ctx context.Context, c httpDoer, leagueID string) (LeagueRules, error) {
	body, err := requestLeagueRules(ctx, c, leagueID)
	if err != nil {
		return LeagueRules{}, fmt.Errorf("rules of league %s: %w", leagueID, err)
	}
	r, err := ParseLeagueRules(body, leagueID)
	if err != nil {
		return LeagueRules{}, fmt.Errorf("rules of league %s: %w", leagueID, err)
	}
	return r, nil
}

// requestLeagueRules sends the request of the "League Rules" page of Fantrax.
//
// The public getLeagueInfo request gave these values until December 2026. It
// now needs an API key. This one needs a signed-in user.
//
// THE LEAGUE IN THE URL DECIDES. Measured on 2026-12-15: Fantrax ignored a
// different leagueId in the message and gave the rules of the league in the
// URL. ParseLeagueRules checks which league the answer is for.
func requestLeagueRules(ctx context.Context, c httpDoer, leagueID string) ([]byte, error) {
	payload, err := json.Marshal(auth_client.BuildFullRequest(
		[]auth_client.FantraxMessage{{Method: "getLeagueRules", Data: map[string]interface{}{"leagueId": leagueID}}},
		"https://www.fantrax.com/fantasy/league/"+url.PathEscape(leagueID)+"/rules",
	))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://www.fantrax.com/fxpa/req?leagueId="+url.QueryEscape(leagueID), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// statusOf reads this text to decide if a retry can help.
		return nil, fmt.Errorf("API returned non-200 status code: %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// The parts of the answer that the parser reads. A section has blocks. A block
// has labeled items, one table, or groups of tabs that hold more blocks.
type (
	rulesPageError struct {
		Code string `json:"code"`
		Text string `json:"text"`
	}
	rulesCell struct {
		Text  string   `json:"text"`
		Short string   `json:"short"`
		Lines []string `json:"lines"`
	}
	rulesTable struct {
		Columns []struct {
			Label string `json:"label"`
		} `json:"columns"`
		Rows [][]rulesCell `json:"rows"`
	}
	rulesBlock struct {
		Items []struct {
			Label string          `json:"label"`
			Value json.RawMessage `json:"value"`
		} `json:"items"`
		Table *rulesTable `json:"table"`
		Tabs  []struct {
			Blocks []rulesBlock `json:"blocks"`
		} `json:"tabs"`
	}
	rulesSection struct {
		Blocks []rulesBlock `json:"blocks"`
	}
)

// columns returns the index of each column label.
func (t rulesTable) columns() map[string]int {
	out := map[string]int{}
	for i, c := range t.Columns {
		out[c.Label] = i
	}
	return out
}

func (c rulesCell) value() string {
	if len(c.Lines) > 0 {
		return strings.Join(c.Lines, ", ")
	}
	return strings.TrimSpace(c.Text)
}

// ParseLeagueRules reads the answer to getLeagueRules for leagueID.
//
// IT NEVER DROPS A RULE THAT IT DOES NOT UNDERSTAND. There are two results for
// such a rule, and the difference matters:
//
//   - An ERROR means that the answer cannot be read: a refusal, another league,
//     or another page layout. It says nothing about the league, so the last
//     good copy stays in use.
//   - A REASON in Unsupported means that the answer was read, and the league has
//     a rule that RosterBot does not implement. Runs for the league stop.
//
// A category with zero points and a slot with zero places have no effect, so an
// unknown one is allowed.
func ParseLeagueRules(body []byte, leagueID string) (LeagueRules, error) {
	var doc struct {
		PageError *rulesPageError `json:"pageError"`
		Responses []struct {
			PageError *rulesPageError `json:"pageError"`
			Data      struct {
				Sections []rulesSection `json:"sections"`
			} `json:"data"`
		} `json:"responses"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return LeagueRules{}, fmt.Errorf("parse: %w", err)
	}
	if e := doc.PageError; e != nil && e.Code != "" {
		return LeagueRules{}, fmt.Errorf("fantrax refused: %s", e.Code)
	}
	if len(doc.Responses) == 0 {
		return LeagueRules{}, fmt.Errorf("the answer has no response")
	}
	if e := doc.Responses[0].PageError; e != nil && e.Code != "" {
		return LeagueRules{}, fmt.Errorf("fantrax refused: %s", e.Code)
	}

	items := map[string]string{}
	var tables []rulesTable
	var walk func([]rulesBlock)
	walk = func(blocks []rulesBlock) {
		for _, b := range blocks {
			for _, it := range b.Items {
				var v string
				// A value that is not text is not one that is read here.
				if json.Unmarshal(it.Value, &v) == nil && it.Label != "" {
					items[it.Label] = strings.TrimSpace(v)
				}
			}
			if b.Table != nil {
				tables = append(tables, *b.Table)
			}
			for _, t := range b.Tabs {
				walk(t.Blocks)
			}
		}
	}
	for _, s := range doc.Responses[0].Data.Sections {
		walk(s.Blocks)
	}

	if got := items["League ID"]; got != leagueID {
		return LeagueRules{}, fmt.Errorf("asked for league %s and the answer is for league %q", leagueID, got)
	}
	r := LeagueRules{LeagueID: leagueID}
	switch system := items["Scoring System"]; system {
	case "":
		return LeagueRules{}, fmt.Errorf("the answer has no scoring system")
	case supportedScoringSystem:
	default:
		// The other rules of such a league have another form. Do not read them.
		r.Unsupported = []string{fmt.Sprintf("the scoring system is %q, and RosterBot supports %q only",
			system, supportedScoringSystem)}
		return r, nil
	}

	if err := r.readScoring(tables); err != nil {
		return LeagueRules{}, err
	}
	if err := r.readSlots(tables); err != nil {
		return LeagueRules{}, err
	}
	r.ILSlots = countItem(items, "Maximum Injury Reserve Players")
	r.MinorsSlots = countItem(items, "Maximum Minor League Players")
	total := len(r.HitterSlots) + len(r.PitcherSlots)
	if most := countItem(items, "Maximum Active Players"); most != nil && *most < total {
		r.refuse("it allows %d active players and has %d active slots", *most, total)
	}
	if !r.usable() {
		return LeagueRules{}, fmt.Errorf("the answer gives no points or no slots for hitters or pitchers")
	}
	return r, nil
}

func (r *LeagueRules) refuse(format string, args ...any) {
	if reason := fmt.Sprintf(format, args...); !slices.Contains(r.Unsupported, reason) {
		r.Unsupported = append(r.Unsupported, reason)
	}
}

func countItem(items map[string]string, label string) *int {
	n, err := strconv.Atoi(items[label])
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

// shortNameRe finds the short name at the end of a full name: "Holds (HLD)".
var shortNameRe = regexp.MustCompile(`\(([^()]+)\)$`)

func (c rulesCell) shortName() string {
	if c.Short != "" {
		return c.Short
	}
	if m := shortNameRe.FindStringSubmatch(strings.TrimSpace(c.Text)); m != nil {
		return m[1]
	}
	return ""
}

func (r *LeagueRules) readScoring(tables []rulesTable) error {
	r.HitterScoring, r.PitcherScoring = ScoringWeights{}, ScoringWeights{}
	found := false
	for _, t := range tables {
		cols := t.columns()
		group, okGroup := cols["Scoring Group"]
		category, okCategory := cols["Scoring Category"]
		if !okGroup || !okCategory {
			continue
		}
		points, okPoints := cols["Points"]
		if !okPoints {
			return fmt.Errorf("the scoring table has no points column")
		}
		for label := range cols {
			switch {
			case label == "Scoring Group" || label == "Scoring Category" || label == "Points":
			case strings.HasPrefix(label, "Pos"):
				r.refuse("its points depend on the position of the player")
			default:
				return fmt.Errorf("the scoring table has an unknown column %q", label)
			}
		}
		found = true
		for _, row := range t.Rows {
			if len(row) != len(t.Columns) {
				return fmt.Errorf("a scoring row has %d cells for %d columns", len(row), len(t.Columns))
			}
			r.addScoring(row[group].value(), row[category], row[points].value())
		}
	}
	if !found {
		return fmt.Errorf("the answer has no scoring table")
	}
	return nil
}

func (r *LeagueRules) addScoring(group string, category rulesCell, points string) {
	name := category.shortName()
	if name == "" {
		name = category.value()
	}
	pts, err := strconv.ParseFloat(points, 64)
	if err != nil {
		r.refuse("the points of %s category %s are %q, not one number", group, name, points)
		return
	}
	if pts == 0 {
		return
	}
	var weights ScoringWeights
	known := false
	switch group {
	case "Hitting":
		weights, known = r.HitterScoring, scoring.KnownHitter(name)
	case "Pitching":
		weights, known = r.PitcherScoring, scoring.KnownPitcher(name)
	default:
		r.refuse("the scoring group %q is not known", group)
		return
	}
	if !known {
		r.refuse("the %s category %q is not known", group, name)
		return
	}
	if have, ok := weights[name]; ok && have != pts {
		r.refuse("the %s category %s has different points: %g and %g", group, name, have, pts)
		return
	}
	weights[name] = pts
}

// The order of the slots: specific positions first, general ones last.
var (
	hitterSlotOrder  = []string{"C", "1B", "2B", "3B", "SS", "INF", "OF", "UT"}
	pitcherSlotOrder = []string{"SP", "RP", "P"}
)

func (r *LeagueRules) readSlots(tables []rulesTable) error {
	places := map[string]int{}
	found := false
	for _, t := range tables {
		cols := t.columns()
		pos, okPos := cols["Pos"]
		most, okMost := cols["Max Active"]
		if !okPos || !okMost {
			continue
		}
		found = true
		for _, row := range t.Rows {
			if len(row) != len(t.Columns) {
				return fmt.Errorf("a slot row has %d cells for %d columns", len(row), len(t.Columns))
			}
			name := row[pos].shortName()
			if name == "" {
				name = row[pos].value()
			}
			n, err := strconv.Atoi(row[most].value())
			switch {
			case err != nil || n < 0:
				r.refuse("the slot %s has %q active places, not one number", name, row[most].value())
			case n == 0:
			case !slices.Contains(hitterSlotOrder, name) && !slices.Contains(pitcherSlotOrder, name):
				r.refuse("the slot %q is not known", name)
			default:
				places[name] += n
			}
		}
	}
	if !found {
		return fmt.Errorf("the answer has no slot table")
	}
	expand := func(order []string, ids map[string]string) (out []Slot) {
		for _, name := range order {
			for range places[name] {
				out = append(out, Slot{PosID: ids[name], PosName: name})
			}
		}
		return out
	}
	r.HitterSlots = expand(hitterSlotOrder, posNameToID)
	r.PitcherSlots = expand(pitcherSlotOrder, pitcherPosNameToID)
	return nil
}
