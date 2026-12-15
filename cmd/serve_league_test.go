package cmd

import (
	"context"
	"errors"
	"testing"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/statestore"
)

// `serve` must read the files that a local run for that league writes.
func TestLocalLeagueStores_ReadsWhatALocalRunWrites(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("ROSTERBOT_USER_ID", "u1")
	t.Setenv("STATE_BUCKET", "")
	for league, body := range map[string]string{"": "original", "lg2": "other"} {
		sel := statestore.ForLeague("", league, "u1")
		lineup, err1 := sel.LineupPublisher()
		pool, err2 := sel.AvailablePoolStore()
		roster, err3 := sel.RosterValuesStore()
		if err := errors.Join(err1, err2, err3); err != nil {
			t.Fatal(err)
		}
		for _, pub := range []lineupapi.Publisher{lineup, pool, roster} {
			if err := pub.Publish("k", []byte(body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	v, err := localLeagueStores{lineupDir: ".lineup"}.ForLeague(context.Background(), "", "lg2")
	if err != nil {
		t.Fatal(err)
	}
	for name, st := range map[string]lineupapi.ObjectStore{"lineup": v.Lineups, "pool": v.AvailablePool, "roster": v.RosterValues} {
		if b, ok, err := st.Get(context.Background(), "k"); err != nil || !ok || string(b) != "other" {
			t.Errorf("%s = %q %v %v, want other", name, b, ok, err)
		}
	}
	if _, err := (localLeagueStores{}).ForLeague(context.Background(), "", ""); err == nil {
		t.Error("an empty league gave stores")
	}
}
