package fantrax

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/cache"
	"github.com/pmurley/go-fantrax/auth_client"
)

// seedEntry writes one cache entry that was fetched a year ago, which is older
// than every TTL that the client uses for live data.
func seedEntry(t *testing.T, st cache.Store, key string, v any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"fetched_at": time.Now().AddDate(-1, 0, 0), "data": v})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(key, raw); err != nil {
		t.Fatal(err)
	}
}

func storedClient(t *testing.T, season int, base cache.Store) *Client {
	t.Helper()
	t.Setenv("FANTRAX_COOKIES", "") // NewStoredClient sets it; this restores it
	// Credentials that would start a browser login if the client asked for one.
	t.Setenv("FANTRAX_USERNAME", "nobody@example.test")
	t.Setenv("FANTRAX_PASSWORD", "not-a-password")
	ro := cache.NewReadOnlyStore(base, StoredAtAnyAge)
	cache.SetDefaultStore(ro)
	t.Cleanup(func() { cache.SetDefaultStore(nil) })
	c, err := NewStoredClient("lg", "t1", season, ro)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The season of the test is last year, so the bracket entry has a year in its
// key that is not the year that GetPlayoffBracket asks for.
func TestStoredClient_ReadsAPastSeasonAtAnyAge(t *testing.T) {
	season := time.Now().UTC().Year() - 1
	base := cache.NewMemStore()
	start := time.Date(season, 3, 25, 0, 0, 0, 0, time.UTC)
	end := time.Date(season, 9, 27, 0, 0, 0, 0, time.UTC)
	seedEntry(t, base, cache.Key(keySeasonRange, "lg"), seasonDateRange{First: start, Last: end})
	seedEntry(t, base, cache.Key(keyLeagueRules, "lg"), LeagueRules{
		LeagueID: "lg", HitterScoring: ScoringWeights{"HR": 4}, PitcherScoring: ScoringWeights{"K": 1},
		HitterSlots: []Slot{{PosID: "001", PosName: "C"}}, PitcherSlots: []Slot{{PosID: "017", PosName: "P"}}})
	seedOldRules(t, base, 2) // an older copy, which must not win
	seedEntry(t, base, cache.Key(keyPlayoffs, "lg", strconv.Itoa(season)),
		auth_client.PlayoffBracket{Rounds: []auth_client.PlayoffRound{{Number: 1, ScoringPeriod: 23}}})
	c := storedClient(t, season, base)

	gotStart, gotEnd, err := c.GetSeasonDateRange()
	if err != nil || !gotStart.Equal(start) || !gotEnd.Equal(end) {
		t.Errorf("GetSeasonDateRange = %v, %v, %v", gotStart, gotEnd, err)
	}
	if slots, err := c.GetActiveSlots(); err != nil || len(slots) != 1 {
		t.Errorf("GetActiveSlots = %v, %v, want one slot", slots, err)
	}
	if b, err := c.GetPlayoffBracket(); err != nil || len(b.Rounds) != 1 {
		t.Errorf("GetPlayoffBracket = %+v, %v, want the bracket of %d", b, err, season)
	}
	if _, found, _ := base.Get(cache.Key(keyPlayoffs, "lg", strconv.Itoa(season+1))); found {
		t.Error("the renamed bracket entry reached the base store")
	}
}

func seedOldRules(t *testing.T, st cache.Store, hitterSlots int) {
	t.Helper()
	seedEntry(t, st, "fantrax-hitter-scoring-lg", ScoringWeights{"HR": 5})
	seedEntry(t, st, "fantrax-pitcher-scoring-lg", ScoringWeights{"K": 2})
	seedEntry(t, st, "fantrax-hitter-slots-lg", make([]Slot, hitterSlots))
	seedEntry(t, st, "fantrax-pitcher-slots-lg", []Slot{{PosID: "017", PosName: "P"}})
}

// The 2026 rules are stored under the four keys that older code used.
func TestStoredClient_ReadsTheRulesOfOlderCode(t *testing.T) {
	base := cache.NewMemStore()
	seedOldRules(t, base, 2)
	r, err := storedClient(t, 2026, base).GetLeagueRules()
	if err != nil || r.HitterScoring["HR"] != 5 || r.PitcherScoring["K"] != 2 || len(r.HitterSlots) != 2 || len(r.PitcherSlots) != 1 {
		t.Errorf("GetLeagueRules = %+v, %v", r, err)
	}
	if _, found, _ := base.Get(cache.Key(keyLeagueRules, "lg")); found {
		t.Error("the built entry reached the base store")
	}
}

// Rules with one empty or absent part are not rules.
func TestStoredClient_RefusesIncompleteOldRules(t *testing.T) {
	empty, absent := cache.NewMemStore(), cache.NewMemStore()
	seedOldRules(t, empty, 0)
	seedEntry(t, absent, "fantrax-hitter-scoring-lg", ScoringWeights{"HR": 5})
	for name, base := range map[string]cache.Store{"empty slots": empty, "one key of four": absent} {
		if r, err := storedClient(t, 2026, base).GetLeagueRules(); !errors.Is(err, ErrNotStored) {
			t.Errorf("%s: GetLeagueRules = %+v, %v, want ErrNotStored", name, r, err)
		}
	}
}

// With nothing stored, each read must fail with ErrNotStored: no login, no
// request and no retry sleep. auth_client gets cookies before it uses the
// transport, so the refusing transport alone let a miss start a browser login.
// withRetry would also wait ten seconds.
func TestStoredClient_MissIsErrNotStored(t *testing.T) {
	c := storedClient(t, time.Now().UTC().Year(), cache.NewMemStore())
	begin := time.Now()
	for name, call := range map[string]func() error{
		"GetActiveSlots":            func() error { _, err := c.GetActiveSlots(); return err },
		"GetPitcherScoringWeights":  func() error { _, err := c.GetPitcherScoringWeights(); return err },
		"GetScoringPeriodsAndTeams": func() error { _, _, _, err := c.GetScoringPeriodsAndTeams(); return err },
		"GetPlayoffBracket":         func() error { _, err := c.GetPlayoffBracket(); return err },
		"DailyFantasyPoints": func() error {
			d := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
			_, err := c.DailyFantasyPoints("t1", d, d, d, ".cache", PastPeriodTTL)
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrNotStored) {
			t.Errorf("%s = %v, want ErrNotStored", name, err)
		}
	}
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("the misses took %s, so a refused request was retried", took)
	}
}
