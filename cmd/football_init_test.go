package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// SLEEPER_LEAGUE_ID is football-values' requirement alone: the multi-league
// jobs discover their leagues from SLEEPER_USER_ID and never read it, so the
// shared loader must not fail them over it.
func TestLoadFootballConfig_SleeperLeagueIDIsOptionalAtLoad(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "")
	cfg, err := loadFootballConfig()
	if err != nil {
		t.Fatalf("loadFootballConfig must load without SLEEPER_LEAGUE_ID: %v", err)
	}
	if err := cfg.requireSleeperLeagueID(); err == nil {
		t.Error("requireSleeperLeagueID must fail when unset -- football-values has nothing to read")
	}
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")
	cfg, err = loadFootballConfig()
	if err != nil || cfg.requireSleeperLeagueID() != nil {
		t.Errorf("league id not read: %+v (%v)", cfg, err)
	}
}

func TestLoadFootballConfigDefaultsDynastyFormat(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")
	t.Setenv("DYNASTY_FORMAT", "")

	cfg, err := loadFootballConfig()
	if err != nil {
		t.Fatalf("loadFootballConfig: %v", err)
	}
	if cfg.DynastyFormat != "sf_dynasty" {
		t.Errorf("DynastyFormat = %q, want default sf_dynasty", cfg.DynastyFormat)
	}
}

func TestLoadFootballConfigHonorsDynastyFormatOverride(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")
	t.Setenv("DYNASTY_FORMAT", "non_sf_redraft")

	cfg, err := loadFootballConfig()
	if err != nil {
		t.Fatalf("loadFootballConfig: %v", err)
	}
	if cfg.DynastyFormat != "non_sf_redraft" {
		t.Errorf("DynastyFormat = %q, want non_sf_redraft", cfg.DynastyFormat)
	}
}

func TestLoadFootballConfigPushoverKeysDefaultToBasePair(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")
	t.Setenv("FOOTBALL_PUSHOVER_USER_KEY", "")
	t.Setenv("FOOTBALL_PUSHOVER_GROUP_KEY", "")
	t.Setenv("PUSHOVER_USER_KEY", "base-user")
	t.Setenv("PUSHOVER_GROUP_KEY", "base-group")

	cfg, err := loadFootballConfig()
	if err != nil {
		t.Fatalf("loadFootballConfig: %v", err)
	}
	if cfg.FootballPushoverUserKey != "base-user" {
		t.Errorf("FootballPushoverUserKey = %q, want base-user (fallback)", cfg.FootballPushoverUserKey)
	}
	if cfg.FootballPushoverGroupKey != "base-group" {
		t.Errorf("FootballPushoverGroupKey = %q, want base-group (fallback)", cfg.FootballPushoverGroupKey)
	}
}

func TestLoadFootballConfigPushoverKeysPreferFootballSpecific(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")
	t.Setenv("FOOTBALL_PUSHOVER_USER_KEY", "fb-user")
	t.Setenv("FOOTBALL_PUSHOVER_GROUP_KEY", "fb-group")
	t.Setenv("PUSHOVER_USER_KEY", "base-user")
	t.Setenv("PUSHOVER_GROUP_KEY", "base-group")

	cfg, err := loadFootballConfig()
	if err != nil {
		t.Fatalf("loadFootballConfig: %v", err)
	}
	if cfg.FootballPushoverUserKey != "fb-user" {
		t.Errorf("FootballPushoverUserKey = %q, want fb-user (explicit wins)", cfg.FootballPushoverUserKey)
	}
	if cfg.FootballPushoverGroupKey != "fb-group" {
		t.Errorf("FootballPushoverGroupKey = %q, want fb-group (explicit wins)", cfg.FootballPushoverGroupKey)
	}
}

func TestInitFootballRequiresNoFantraxCreds(t *testing.T) {
	for _, v := range []string{"FANTRAX_USERNAME", "FANTRAX_PASSWORD", "FANTRAX_LEAGUE_ID", "FANTRAX_TEAM_ID"} {
		t.Setenv(v, "")
	}
	t.Setenv("STATE_BUCKET", "")
	t.Setenv("RUN_ID", "")
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")

	cfg, sc, err := initFootball()
	if err != nil {
		t.Fatalf("initFootball: %v (must succeed with zero FANTRAX_* vars set)", err)
	}
	if cfg.SleeperLeagueID != "lg1" {
		t.Errorf("SleeperLeagueID = %q, want lg1", cfg.SleeperLeagueID)
	}
	if sc == nil {
		t.Fatal("initFootball: expected non-nil *sleeper.Client")
	}
}

func TestInitFootballLoadsWithoutSleeperLeagueID(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "")
	t.Setenv("STATE_BUCKET", "")
	t.Setenv("RUN_ID", "")

	if _, _, err := initFootball(); err != nil {
		t.Fatalf("initFootball must succeed without SLEEPER_LEAGUE_ID (the multi-league jobs never read it): %v", err)
	}
}

func TestInitFootballSetsClientCacheDirUnlessNoCache(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")
	t.Setenv("STATE_BUCKET", "")
	t.Setenv("RUN_ID", "")

	origNoCache := noCache
	t.Cleanup(func() { noCache = origNoCache })

	noCache = false
	_, sc, err := initFootball()
	if err != nil {
		t.Fatalf("initFootball: %v", err)
	}
	if sc.CacheDir != cacheDir {
		t.Errorf("CacheDir = %q, want %q (cache enabled)", sc.CacheDir, cacheDir)
	}

	noCache = true
	_, sc, err = initFootball()
	if err != nil {
		t.Fatalf("initFootball (--no-cache): %v", err)
	}
	if sc.CacheDir != "" {
		t.Errorf("CacheDir = %q, want empty (--no-cache set)", sc.CacheDir)
	}
}

func TestLoadFootballConfig_SleeperUserIDIsOptionalAtLoad(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "L")
	t.Setenv("SLEEPER_USER_ID", "")
	cfg, err := loadFootballConfig()
	if err != nil {
		t.Fatalf("football-values must still load without SLEEPER_USER_ID: %v", err)
	}
	if err := cfg.requireSleeperUserID(); err == nil {
		t.Errorf("requireSleeperUserID must fail when unset")
	}
	t.Setenv("SLEEPER_USER_ID", "738883211463155712")
	cfg, err = loadFootballConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SleeperUserID != "738883211463155712" || cfg.requireSleeperUserID() != nil {
		t.Errorf("user id not read: %+v", cfg)
	}
}

// SLEEPER_FORMAT_OVERRIDES is read by the multi-league jobs alone. Parsing it
// in the shared loader let a malformed value stop football-values, the daily
// value store producer, over a variable it never uses (rosterbot-eyso). This
// drives the real command: a cancelled context stops it at its first Sleeper
// read, so reaching that read proves the bad value did not stop the run.
func TestRunFootballValues_IgnoresABadFormatOverride(t *testing.T) {
	t.Setenv("SLEEPER_LEAGUE_ID", "lg1")
	t.Setenv("STATE_BUCKET", "")
	t.Setenv("RUN_ID", "")
	t.Setenv("SLEEPER_FORMAT_OVERRIDES", "1=nope")
	origNoCache, origDate := noCache, footballValuesDate
	t.Cleanup(func() { noCache, footballValuesDate = origNoCache, origDate })
	noCache, footballValuesDate = true, ""

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	err := runFootballValues(cmd, nil)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "sleeper league") {
		t.Errorf("err = %v, want the run to reach its first Sleeper read: football-values never uses the overrides", err)
	}
}
