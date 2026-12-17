package cmd

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
)

// twoLeagueUser is a user with the original league and one more.
func twoLeagueUser(uid lineupapi.UserID, orig, other bool) *lineupapi.User {
	u := &lineupapi.User{ID: uid, TeamID: "tenant-team", Memberships: []lineupapi.Membership{
		{Platform: lineupapi.PlatformFantrax, LeagueID: "league-1", TeamID: "tenant-team"},
		{Platform: lineupapi.PlatformFantrax, LeagueID: "league-2", TeamID: "team-in-2",
			AutoApply: other, ConsentRecorded: true},
	}}
	u.SetOriginalAutoApply(orig)
	return u
}

func selectLeague(t *testing.T, league string) {
	t.Helper()
	t.Setenv("FANTRAX_LEAGUE_ID", "league-1")
	t.Setenv("ROSTERBOT_LEAGUE_ID", league)
}

// The original league keeps its league, its proven team and its consent, also
// when the user has another league with the opposite choice.
func TestTenantRunConfig_OriginalLeagueIsUnchangedByASecondLeague(t *testing.T) {
	uid := lineupapi.UserID("tenant-1")
	for _, selected := range []string{"", "league-1"} {
		for _, orig := range []bool{false, true} {
			selectLeague(t, selected)
			cfg := envConfig()
			cfg.AutoApply = true
			dir := stubDirectory{stubConns: stubConns{conn: connFor(t, uid, lineupapi.ConnVerified)},
				user: twoLeagueUser(uid, orig, !orig)}
			if err := tenantRunConfig(context.Background(), cfg, uid, dir, stubOpener{}); err != nil {
				t.Fatal(err)
			}
			if cfg.LeagueID != "league-1" || cfg.TeamID != "tenant-team" || cfg.AutoApply != orig {
				t.Errorf("selected=%q consent=%v: league=%s team=%s auto=%v",
					selected, orig, cfg.LeagueID, cfg.TeamID, cfg.AutoApply)
			}
		}
	}
}

// A second league takes its own league and team, and it only proposes, also
// with its stored consent on (until rosterbot-2d8z.3). That Emit writes nothing
// with AutoApply false is TestEmit_AnotherLeagueWritesNoLineup.
func TestTenantRunConfig_SecondLeague(t *testing.T) {
	uid := lineupapi.UserID("tenant-1")
	selectLeague(t, "league-2")
	for _, orig := range []bool{false, true} {
		for _, other := range []bool{false, true} {
			cfg := envConfig()
			cfg.AutoApply = true
			cfg.ILSlots, cfg.MinorsSlots = 6, 10
			dir := stubDirectory{stubConns: stubConns{conn: connFor(t, uid, lineupapi.ConnVerified)},
				user: twoLeagueUser(uid, orig, other)}
			if err := tenantRunConfig(context.Background(), cfg, uid, dir, stubOpener{}); err != nil {
				t.Fatal(err)
			}
			if cfg.LeagueID != "league-2" || cfg.TeamID != "team-in-2" {
				t.Errorf("target = %s/%s, want league-2/team-in-2", cfg.LeagueID, cfg.TeamID)
			}
			if cfg.AutoApply {
				t.Errorf("original=%v other=%v: the run may write", orig, other)
			}
			// They are the counts of the original league.
			if cfg.ILSlots != 0 || cfg.MinorsSlots != 0 {
				t.Errorf("IL %d and minors %d slots came from the environment", cfg.ILSlots, cfg.MinorsSlots)
			}
		}
	}
}

// A league that the user is not in stops the run with no usable credentials.
func TestTenantRunConfig_AnUnavailableLeagueStopsTheRun(t *testing.T) {
	uid := lineupapi.UserID("tenant-1")
	conns := stubConns{conn: connFor(t, uid, lineupapi.ConnVerified)}
	for name, dir := range map[string]stubDirectory{
		"not a member":       {stubConns: conns, user: twoLeagueUser(uid, true, true)},
		"profile read fails": {stubConns: conns, userErr: errors.New("dynamo down")},
		"profile missing":    {stubConns: conns},
	} {
		selectLeague(t, "league-9")
		cfg := envConfig()
		cfg.AutoApply = true
		err := tenantRunConfig(context.Background(), cfg, uid, dir, stubOpener{})
		if !errors.Is(err, lineupapi.ErrLeagueNotAvailable) {
			t.Errorf("%s: err = %v, want ErrLeagueNotAvailable", name, err)
		}
		if cfg.Username != "" || cfg.Password != "" || cfg.TeamID != "" || cfg.AutoApply {
			t.Errorf("%s: the refusal left a usable config: %+v", name, cfg)
		}
		if os.Getenv("FANTRAX_USERNAME") != "" || os.Getenv("FANTRAX_COOKIES") != "" {
			t.Errorf("%s: the refusal left credentials in the environment", name)
		}
	}
}

// With no user directory there is no membership to read the team from.
func TestResolveTenantCredentials_EnvModeRefusesAnotherLeague(t *testing.T) {
	t.Setenv("IDENTITY_TABLE", "")
	selectLeague(t, "league-2")
	if err := resolveTenantCredentials(context.Background(), envConfig()); err == nil {
		t.Error("env mode accepted another league with the operator's team")
	}
	selectLeague(t, "league-1")
	if err := resolveTenantCredentials(context.Background(), envConfig()); err != nil {
		t.Errorf("env mode refused the original league: %v", err)
	}
}

// Design decision D7: the league-wide reports stay on the original league.
func TestOnlyOptimizeAcceptsAnotherLeague(t *testing.T) {
	selectLeague(t, "league-2")
	for _, c := range rootCmd.Commands() {
		if err := checkRunLeague(c); (err == nil) != (c.Name() == "optimize") {
			t.Errorf("%s: checkRunLeague = %v", c.Name(), err)
		}
	}
	if err := checkRunLeague(nil); err == nil {
		t.Error("an unknown command accepted another league")
	}
	selectLeague(t, "")
	for _, c := range append(rootCmd.Commands(), (*cobra.Command)(nil)) {
		if err := checkRunLeague(c); err != nil {
			t.Errorf("the original league was refused: %v", err)
		}
	}
}

// opsalert and JOB_SCHEDULES match a run by its command string, so the league
// selection must not become part of it.
func TestNoScheduleNamesALeague(t *testing.T) {
	src, err := os.ReadFile("../infra/infra.go")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`ROSTERBOT_LEAGUE_ID|--league`).Match(src) {
		t.Error("infra.go selects a league; a scheduled run must act on the original league")
	}
	if optimizeCmd.Flags().Lookup("league") != nil {
		t.Error("optimize has a league flag; its value would change the command string")
	}
}

// Every Fantrax command gets the guard from initApp, before it opens a store.
func TestInitApp_RefusesAnotherLeague(t *testing.T) {
	for k, v := range map[string]string{"FANTRAX_USERNAME": "u", "FANTRAX_PASSWORD": "p",
		"FANTRAX_TEAM_ID": "tm", "IDENTITY_TABLE": "", "STATE_BUCKET": ""} {
		t.Setenv(k, v)
	}
	selectLeague(t, "league-2")
	prev := activeCommand
	activeCommand = recapCmd
	t.Cleanup(func() { activeCommand = prev })
	_, _, err := initApp(nil)
	if err == nil || !strings.Contains(err.Error(), "original league only") {
		t.Errorf("initApp for recap = %v, want the league refusal", err)
	}
}
