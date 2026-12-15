package cmd

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/notify"
)

// What connect records about the leagues of an account (rosterbot-2d8z.1.1).
// All of these drive connectTenant, not the helper, for the reason the other
// connect tests do: the rules are properties of the call site.

func mlb(league, team string) fantrax.AccountLeague {
	return fantrax.AccountLeague{LeagueID: league, LeagueName: "Name " + league, TeamID: team, Sport: fantrax.SportMLB}
}

func accountLeagues(ls ...fantrax.AccountLeague) func(context.Context) ([]fantrax.AccountLeague, error) {
	return func(context.Context) ([]fantrax.AccountLeague, error) { return ls, nil }
}

// claimedPairs is the league and team of every membership claimed, in order.
func claimedPairs(conns *postAuthConns) []string {
	out := []string{}
	for _, m := range conns.memberships {
		out = append(out, m.LeagueID+"/"+m.TeamID)
	}
	return out
}

func TestConnectTenant_RecordsTheOnlyLeagueAsAMembership(t *testing.T) {
	conns, feed := pendingConn(t), &memFeed{}
	d := postAuthDeps(t, conns, feed, &bytes.Buffer{})

	if err := connectTenant(context.Background(), "alice", d); err != nil {
		t.Fatalf("connectTenant: %v", err)
	}

	want := []lineupapi.Membership{{
		Platform: lineupapi.PlatformFantrax, LeagueID: "lg1", TeamID: "tenant-team",
		DisplayName: "Dynasty One", Writable: true, AutoApply: false,
	}}
	if !reflect.DeepEqual(conns.memberships, want) {
		t.Errorf("memberships = %+v, want %+v", conns.memberships, want)
	}
	// The original path did not change: same claim, same verified record.
	if !reflect.DeepEqual(conns.claimed, []string{"tenant-team"}) {
		t.Errorf("ClaimTeam calls = %v, want the original team", conns.claimed)
	}
	if got := lastPut(t, conns); got.Status != lineupapi.ConnVerified || got.TeamID != "tenant-team" {
		t.Errorf("record = %q/%q, want verified tenant-team", got.Status, got.TeamID)
	}
	if conns.putsAtClaim != 1 {
		t.Errorf("%d records written before the first league claim, want 1: a problem "+
			"with the leagues must find the connection already verified", conns.putsAtClaim)
	}
	if len(feed.written) != 0 {
		t.Errorf("feed = %+v, want nothing to tell the user", feed.written)
	}
}

func TestConnectTenant_RecordsEveryBaseballLeague(t *testing.T) {
	conns := pendingConn(t)
	d := postAuthDeps(t, conns, &memFeed{}, &bytes.Buffer{})
	football := mlb("lg-nfl", "tm-nfl")
	football.Sport = "NFL"
	d.leagues = accountLeagues(mlb("lg2", "tm2"), mlb("lg1", "tenant-team"), football, mlb("lg3", "tm3"))

	if err := connectTenant(context.Background(), "alice", d); err != nil {
		t.Fatalf("connectTenant: %v", err)
	}
	if got, want := claimedPairs(conns), []string{"lg2/tm2", "lg1/tenant-team", "lg3/tm3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("claimed %v, want %v", got, want)
	}
	for _, m := range conns.memberships {
		if m.AutoApply {
			t.Errorf("league %s starts with auto_apply on; only the user can give that consent", m.LeagueID)
		}
	}
	// Other leagues never move the original team.
	if !reflect.DeepEqual(conns.claimed, []string{"tenant-team"}) {
		t.Errorf("ClaimTeam calls = %v, want only the original team", conns.claimed)
	}
}

// A commissioner can run a league and have no team in it.
func TestConnectTenant_ACommissionerWithNoTeam(t *testing.T) {
	t.Run("in another league, that league is skipped", func(t *testing.T) {
		conns, feed, out := pendingConn(t), &memFeed{}, &bytes.Buffer{}
		d := postAuthDeps(t, conns, feed, out)
		d.leagues = accountLeagues(mlb("lg-run", ""), mlb("lg1", "tenant-team"), mlb("lg2", "tm2"))

		if err := connectTenant(context.Background(), "alice", d); err != nil {
			t.Fatalf("connectTenant: %v", err)
		}
		if got, want := claimedPairs(conns), []string{"lg1/tenant-team", "lg2/tm2"}; !reflect.DeepEqual(got, want) {
			t.Errorf("claimed %v, want %v", got, want)
		}
		if !strings.Contains(out.String(), "lg-run") {
			t.Errorf("the skipped league is not in the run log:\n%s", out.String())
		}
		if len(feed.written) != 0 {
			t.Errorf("feed = %+v; a league with no team is not a problem to report", feed.written)
		}
	})

	// The original league decides no_team, with or without other leagues.
	t.Run("in the original league, connect is no_team and claims nothing", func(t *testing.T) {
		conns := teamlessConn(t)
		d := postAuthDeps(t, conns, &memFeed{}, &bytes.Buffer{})
		d.teams = ownedTeams()
		d.leagues = accountLeagues(mlb("lg1", ""), mlb("lg2", "tm2"))

		if err := connectTenant(context.Background(), "alice", d); err != nil {
			t.Fatalf("connectTenant: %v (a tenant-actionable outcome exits zero)", err)
		}
		if got := lastPut(t, conns); got.LastError != lineupapi.ConnErrNoTeam || got.Status == lineupapi.ConnVerified {
			t.Errorf("record = %q/%q, want no_team", got.Status, got.LastError)
		}
		if len(conns.memberships) != 0 || len(conns.claimed) != 0 {
			t.Errorf("claimed %v and %v on a failed connect", claimedPairs(conns), conns.claimed)
		}
	})
}

// Two teams in one league: the original league uses the team that proveTeam
// confirmed, and any other league is skipped. Neither is settled by position.
func TestConnectTenant_TwoTeamsInOneLeague(t *testing.T) {
	conns, out := pendingConn(t), &bytes.Buffer{}
	d := postAuthDeps(t, conns, &memFeed{}, out)
	d.teams = ownedTeams("other", "tenant-team")
	d.leagues = accountLeagues(mlb("lg1", "other"), mlb("lg1", "tenant-team"), mlb("lg2", "a"), mlb("lg2", "b"), mlb("lg3", "c"), mlb("lg3", "c"))

	if err := connectTenant(context.Background(), "alice", d); err != nil {
		t.Fatalf("connectTenant: %v", err)
	}
	if got, want := claimedPairs(conns), []string{"lg1/tenant-team", "lg3/c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("claimed %v, want %v", got, want)
	}
	if !strings.Contains(out.String(), "lg2") {
		t.Errorf("the skipped league is not in the run log:\n%s", out.String())
	}
}

// realUsers answers every user and claim call from a real store, so the
// uniqueness rule under test is the store's and not a fake's.
type realUsers struct {
	*postAuthConns
	users lineupapi.UserStore
}

func (r realUsers) ClaimTeam(ctx context.Context, id lineupapi.UserID, team string) error {
	return r.users.ClaimTeam(ctx, id, team)
}
func (r realUsers) ClaimFantraxMembership(ctx context.Context, id lineupapi.UserID, m lineupapi.Membership) error {
	return r.users.ClaimFantraxMembership(ctx, id, m)
}
func (r realUsers) GetUser(ctx context.Context, id lineupapi.UserID) (*lineupapi.User, bool, error) {
	return r.users.GetUser(ctx, id)
}

func TestConnectTenant_ATeamHeldByAnotherUserIsSkippedAndReported(t *testing.T) {
	ctx := context.Background()
	users := lineupapi.NewFileUserStore(t.TempDir())
	for _, id := range []lineupapi.UserID{"alice", "bob"} {
		if err := users.CreateUser(ctx, &lineupapi.User{ID: id, Email: string(id) + "@example.test"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := users.ClaimFantraxMembership(ctx, "bob", lineupapi.Membership{
		Platform: lineupapi.PlatformFantrax, LeagueID: "lg2", TeamID: "tm2"}); err != nil {
		t.Fatal(err)
	}

	conns, feed := pendingConn(t), &memFeed{}
	sink := &fakeDeliverSink{}
	withFakeDispatcher(t, &notify.Dispatcher{Sinks: []notify.Sink{sink}})
	d := postAuthDeps(t, conns, feed, &bytes.Buffer{})
	d.conns = realUsers{postAuthConns: conns, users: users}
	d.leagues = accountLeagues(mlb("lg1", "tenant-team"), mlb("lg2", "tm2"), mlb("lg3", "tm3"))

	if err := connectTenant(ctx, "alice", d); err != nil {
		t.Fatalf("connectTenant: %v", err)
	}
	if got := lastPut(t, conns); got.Status != lineupapi.ConnVerified {
		t.Errorf("status = %q, want verified: one taken team must not cost the other leagues", got.Status)
	}
	alice, _, _ := users.GetUser(ctx, "alice")
	got := []string{}
	for _, m := range alice.Memberships {
		got = append(got, m.LeagueID+"/"+m.TeamID)
	}
	if want := []string{"lg1/tenant-team", "lg3/tm3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("alice's leagues = %v, want %v", got, want)
	}
	if bob, _, _ := users.GetUser(ctx, "bob"); len(bob.Memberships) != 1 {
		t.Errorf("bob's leagues = %+v, want lg2 kept", bob.Memberships)
	}

	if len(feed.written) != 1 {
		t.Fatalf("feed entries = %d, want exactly 1", len(feed.written))
	}
	n := feed.written[0]
	if !strings.Contains(n.Message, "Name lg2") || strings.Contains(n.Message, "Name lg3") {
		t.Errorf("message %q must name the skipped league only", n.Message)
	}
	if n.Status != "info" || n.UserID != "alice" {
		t.Errorf("entry = %+v, want an info entry for alice: the connection worked", n)
	}
	if len(sink.events) != 0 {
		t.Errorf("pushed %+v; the decision was a feed entry with no push", sink.events)
	}
}

// Finding the other leagues is an addition. No failure in it can change the
// result of a connection that Fantrax confirmed.
func TestConnectTenant_ALeagueProblemNeverFailsAProvenConnection(t *testing.T) {
	t.Run("the league list fails", func(t *testing.T) {
		conns, feed, out := pendingConn(t), &memFeed{}, &bytes.Buffer{}
		d := postAuthDeps(t, conns, feed, out)
		d.leagues = func(context.Context) ([]fantrax.AccountLeague, error) { return nil, errors.New("fantrax 524") }

		if err := connectTenant(context.Background(), "alice", d); err != nil {
			t.Fatalf("connectTenant: %v", err)
		}
		if len(conns.put) != 1 || conns.put[0].Status != lineupapi.ConnVerified {
			t.Errorf("records = %+v, want one verified record", conns.put)
		}
		if !strings.Contains(out.String(), "fantrax 524") {
			t.Errorf("the run log hides the failure:\n%s", out.String())
		}
	})

	t.Run("one claim fails in the store, the next league is still added", func(t *testing.T) {
		conns, feed, out := pendingConn(t), &memFeed{}, &bytes.Buffer{}
		conns.leagueErr = map[string]error{"lg2": errors.New("dynamodb throttled")}
		d := postAuthDeps(t, conns, feed, out)
		d.leagues = accountLeagues(mlb("lg1", "tenant-team"), mlb("lg2", "tm2"), mlb("lg3", "tm3"))

		if err := connectTenant(context.Background(), "alice", d); err != nil {
			t.Fatalf("connectTenant: %v", err)
		}
		if got, want := claimedPairs(conns), []string{"lg1/tenant-team", "lg3/tm3"}; !reflect.DeepEqual(got, want) {
			t.Errorf("claimed %v, want %v", got, want)
		}
		if !strings.Contains(out.String(), "dynamodb throttled") {
			t.Errorf("the run log hides the failure:\n%s", out.String())
		}
		// "Another account holds your team" would be false here.
		if len(feed.written) != 0 {
			t.Errorf("feed = %+v; a store error is not a taken team", feed.written)
		}
	})

	t.Run("the original league is not in the list", func(t *testing.T) {
		conns, out := pendingConn(t), &bytes.Buffer{}
		d := postAuthDeps(t, conns, &memFeed{}, out)
		d.leagues = accountLeagues(mlb("lg2", "tm2"))

		if err := connectTenant(context.Background(), "alice", d); err != nil {
			t.Fatalf("connectTenant: %v", err)
		}
		if got := lastPut(t, conns); got.Status != lineupapi.ConnVerified || got.TeamID != "tenant-team" {
			t.Errorf("record = %q/%q, want verified tenant-team", got.Status, got.TeamID)
		}
		if got, want := claimedPairs(conns), []string{"lg2/tm2"}; !reflect.DeepEqual(got, want) {
			t.Errorf("claimed %v, want %v", got, want)
		}
		if !strings.Contains(out.String(), "original league is not in the list") {
			t.Errorf("the run log hides the missing league:\n%s", out.String())
		}
	})

	t.Run("the league list hangs", func(t *testing.T) {
		d := postAuthDeps(t, pendingConn(t), &memFeed{}, &bytes.Buffer{})
		var bounded bool
		d.leagues = func(ctx context.Context) ([]fantrax.AccountLeague, error) {
			_, bounded = ctx.Deadline()
			return nil, nil
		}
		if err := connectTenant(context.Background(), "alice", d); err != nil {
			t.Fatalf("connectTenant: %v", err)
		}
		if !bounded {
			t.Error("the league request has no deadline; the Fantrax client sets none")
		}
	})
}
