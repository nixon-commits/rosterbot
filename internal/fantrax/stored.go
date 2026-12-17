package fantrax

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nixon-commits/rosterbot/internal/cache"
	"github.com/pmurley/go-fantrax/auth_client"
)

// ErrNotStored is what a stored-only client returns for data that the cache
// does not hold.
var ErrNotStored = errors.New("not in the stored Fantrax data, and this client does not ask Fantrax")

// refuseTransport answers each request with ErrNotStored, so a cache miss
// cannot become a request, whichever method missed. It does not stop a login by
// itself: auth_client gets its cookies before it uses the transport. See
// blockLogin.
type refuseTransport struct{}

func (refuseTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, ErrNotStored }

// blockLogin stops auth_client from a browser login in this process. Its
// GetCookies takes FANTRAX_COOKIES first, then a cookie file, and then starts
// Chrome with the credentials in the environment. The environment is the only
// seam that the library has, so a placeholder there ends the search. No request
// carries the placeholder, because the transport refuses each one.
func blockLogin() error { return os.Setenv("FANTRAX_COOKIES", "FX_RM=stored-data-only") }

// StoredAtAnyAge reports whether a cache key holds Fantrax data. For a closed
// season the last copy of it is the correct copy, whatever its age. MLB keys
// are not included: a game log that was cached in June does not have the games
// of July, so its TTL must stay in force.
func StoredAtAnyAge(key string) bool { return strings.HasPrefix(key, "fantrax-") }

// NewStoredClient returns a Client that answers from the cache only. It makes
// no login and it sends nothing to Fantrax, so it needs no credentials and it
// can run in the off-season.
//
// The caller must install store as the process-wide cache store
// (cache.SetDefaultStore), because each cached method reads through that.
// store must serve Fantrax entries at any age; see StoredAtAnyAge.
//
// The MLB backfill inside DailyFantasyPoints can still read the public MLB
// statsapi when a game log is not in the cache.
//
// It changes the environment of the process (see blockLogin), so a process that
// uses it cannot also use a live client.
func NewStoredClient(leagueID, teamID string, season int, store *cache.ReadOnlyStore) (*Client, error) {
	if err := blockLogin(); err != nil {
		return nil, fmt.Errorf("block the Fantrax login: %w", err)
	}
	c := &Client{
		auth:     &auth_client.Client{Client: http.Client{Transport: refuseTransport{}}, LeagueID: leagueID},
		leagueID: leagueID,
		teamID:   teamID,
	}
	// The directory is not used when a default store is installed. It must not
	// be empty, because an empty one turns the cache off.
	c.SetCache(".cache")
	c.adoptOldRules()

	// GetPlayoffBracket names its key with the calendar year of the call. In
	// January that year is not the season that this client reads, so make the
	// season's bracket available under the name that it will ask for. store
	// keeps this entry in memory.
	if year := time.Now().UTC().Year(); year != season {
		raw, found, err := store.Get(cache.Key(keyPlayoffs, leagueID, strconv.Itoa(season)))
		if err != nil {
			return nil, fmt.Errorf("stored playoff bracket: %w", err)
		}
		if found {
			if err := store.Put(cache.Key(keyPlayoffs, leagueID, strconv.Itoa(year)), raw); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

// adoptOldRules makes the rules of a league readable if only older code stored
// them. Until December 2026 the weights and the slots had four keys, and the
// 2026 season exists in no other form. A usable entry under the new key wins.
// The built entry stays in memory, because the store is a ReadOnlyStore.
//
// If a part is absent, nothing is built, and the read of the rules then gives
// ErrNotStored. The rules of a league are used complete or not at all.
func (c *Client) adoptOldRules() {
	_, _ = cache.New[LeagueRules](c.cacheDir, todayTTL).GetKeepLast(cache.Key(keyLeagueRules, c.leagueID), LeagueRules.usable,
		func() (LeagueRules, error) {
			r := LeagueRules{LeagueID: c.leagueID}
			err := errors.Join(
				readOldRule(c, "fantrax-hitter-scoring", &r.HitterScoring),
				readOldRule(c, "fantrax-pitcher-scoring", &r.PitcherScoring),
				readOldRule(c, "fantrax-hitter-slots", &r.HitterSlots),
				readOldRule(c, "fantrax-pitcher-slots", &r.PitcherSlots))
			return r, err
		})
}

func readOldRule[T any](c *Client, key string, into *T) (err error) {
	*into, err = cached(c, cache.Key(key, c.leagueID), tierStable, func() (T, error) {
		var zero T
		return zero, ErrNotStored
	})
	return err
}
