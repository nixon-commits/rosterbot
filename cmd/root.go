package cmd

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/joho/godotenv"
	"github.com/nixon-commits/rosterbot/internal/cache"
	"github.com/nixon-commits/rosterbot/internal/config"
	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/notify"
	"github.com/nixon-commits/rosterbot/internal/statestore"
	"github.com/spf13/cobra"
)

func init() {
	log.SetFlags(0)
	log.SetPrefix("⚡ ")
}

var (
	dryRun  bool
	noCache bool
	verbose bool
)

// cacheDir is the on-disk file cache root shared by every command's Fantrax
// client (via initApp's SetCache call) and by any command that reads/writes
// cache-backed data directly (e.g. backtest, recap, team-values).
const cacheDir = ".cache"

// cacheTTL returns d unless --no-cache is set, in which case it returns 0
// (bypassing the cache entirely).
func cacheTTL(d time.Duration) time.Duration {
	if noCache {
		return 0
	}
	return d
}

var rootCmd = &cobra.Command{
	Use:   "rosterbot",
	Short: "Fantasy baseball roster automation for Fantrax leagues",
}

func init() {
	rootCmd.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "print planned moves without applying them")
	rootCmd.PersistentFlags().BoolVar(&noCache, "no-cache", false, "bypass file cache and fetch fresh data from APIs")
	rootCmd.PersistentFlags().BoolVar(&verbose, "verbose", false, "show detailed log output instead of progress display")
	rootCmd.PersistentPreRun = func(cmd *cobra.Command, args []string) {
		cache.Verbose = verbose
		activeCommand = cmd
	}
}

// activeCommand is the subcommand being executed, recorded by the root's
// PersistentPreRun so initApp's season gate can read its name and flags.
var activeCommand *cobra.Command

// Execute runs the root command.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		code := exitCodeFor(err)
		if code != 0 {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
}

// todayET returns today's date in America/New_York as a UTC midnight timestamp.
// This ensures GHA (which runs on UTC) uses the correct Eastern-time date for
// Fantrax scoring periods.
func todayET() time.Time {
	loc, _ := time.LoadLocation("America/New_York")
	now := time.Now().In(loc)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

// initApp loads configuration and creates a Fantrax client.
//
// When --no-cache isn't set, the client's on-disk cache layer is enabled
// (15m TTL for "today, drifts during the day" data like roster + FA pool;
// 7d TTL for season-stable data like slot counts + scoring weights;
// PastPeriodTTL for settled past-period snapshots via periodCachePolicy).
// All commands
// inherit this — recap, optimize, prospects, etc. don't each need to
// remember to opt in.
func initApp(dates []time.Time) (*config.Config, *fantrax.Client, error) {
	cfg, err := config.Load(dryRun, dates)
	if err != nil {
		return nil, nil, fmt.Errorf("config: %w", err)
	}
	if err := checkRunLeague(activeCommand); err != nil {
		return nil, nil, err
	}
	// BEFORE resolveTenantCredentials, not after (rosterbot-3has). This used
	// to run after the tenant credentials step, on no particular reasoning
	// about ordering between the two — but resolveTenantCredentials reaches
	// into the session ladder (sessionLadder.refresh), and the ladder's own
	// failure path calls recordTenantConnectFailure, which needs
	// notify.Default populated to push a tenant-actionable connect failure
	// through APNs/Pushover rather than only writing the feed record. Wiring
	// it here first is safe: initShared depends only on os.Getenv and
	// statestore.FromEnv()/statestore.Tenant() (verified by reading
	// installNotifyDispatcher, installOutputRecorder and
	// installProgressRecorder in full), never on cfg or on anything
	// resolveTenantCredentials/tenantcreds.go sets up (ddbuser store, KMS
	// opener/sealer) — so neither call depends on the other's output, and the
	// only real constraint is that resolveTenantCredentials must still
	// precede fantrax.NewClient below, which needs cfg.TeamID.
	if err := initShared(); err != nil {
		return nil, nil, err
	}
	// Before the client is built, because NewClient takes cfg.TeamID and a
	// tenant run must reach THEIR roster, never the deployment's. A refusal
	// here stops the command outright rather than falling through to the
	// operator's credentials — fail safe, not fail open (rosterbot-crq.17).
	if err := resolveTenantCredentials(context.Background(), cfg); err != nil {
		return nil, nil, err
	}
	ft, err := fantrax.NewClient(cfg.LeagueID, cfg.TeamID)
	if err != nil {
		return nil, nil, fmt.Errorf("fantrax client: %w", err)
	}
	if !noCache {
		ft.SetCache(cacheDir)
	}
	// The season gate sits here, after the client exists and before any
	// command reads or writes: an in-season-only job outside the season
	// exits 0 with outcome off_season instead of paging, writing junk rows
	// or pushing a dead list (rosterbot-0lyz.4). Year-round commands and
	// explicit --dates windows pass straight through.
	if err := checkSeasonGate(context.Background(), activeCommand, ft, todayET()); err != nil {
		return nil, nil, err
	}
	return cfg, ft, nil
}

// checkRunLeague refuses a run for another Fantrax league (ROSTERBOT_LEAGUE_ID)
// unless the command is optimize. The other commands write reports about the
// complete league, and design decision D7 keeps those on the original league. A
// nil command is refused too, because nothing then says what would run.
//
// Each command that calls initApp gets this check from it. projection-site and
// season-review do not call initApp and read stores of one league, so they call
// this directly.
func checkRunLeague(cmd *cobra.Command) error {
	league := statestore.League()
	if league == "" || (cmd != nil && cmd.Name() == "optimize") {
		return nil
	}
	name := "this command"
	if cmd != nil {
		name = cmd.Name()
	}
	return fmt.Errorf("%s acts on the original league only, and ROSTERBOT_LEAGUE_ID selects %s", name, league)
}

// initShared wires the sport-agnostic middle every command shares regardless
// of which upstream (Fantrax, Sleeper) it talks to: the cache store, the
// cache-notify stale-fallback alert, and the three activity recorders.
// Fantrax-specific setup (config.Load's required-var validation,
// fantrax.NewClient, ft.SetCache) stays in initApp; Sleeper-specific setup
// lives in initFootball. Both call this first so football commands need no
// FANTRAX_* env vars.
func initShared() error {
	// Load .env if present (local dev); ignore error if missing (GHA/Fargate
	// use env directly). config.Load also does this, but initFootball never
	// calls config.Load, so this package needs its own entry point.
	_ = godotenv.Load()

	if !noCache {
		// On Fargate, back the Cache with S3 directly (per-key) instead of
		// local files, so no bulk .cache sync is needed. statestore owns the
		// STATE_BUCKET decision + the cache/ prefix; nil means local (keep the
		// default fsStore).
		st, err := statestore.FromEnv().CacheStore()
		if err != nil {
			return fmt.Errorf("init cache store: %w", err)
		}
		if st != nil {
			cache.SetDefaultStore(st)
		}
	}
	// Surface stale-cache fallbacks (fresh fetch failed, serving cached copy)
	// as a Pushover push when creds are present. Console logging happens
	// unconditionally inside the cache package.
	//
	// The marker store is what makes this survivable during a multi-day
	// upstream outage: every scheduled run is a fresh container, so without
	// durable dedup the same standing failure re-announces itself once per
	// cache key per run. A marker-store error is NOT fatal — the alert simply
	// degrades to a duplicate, which is the safe direction.
	userKey, apiToken := os.Getenv("PUSHOVER_USER_KEY"), os.Getenv("PUSHOVER_API_TOKEN")
	if userKey != "" && apiToken != "" {
		cache.Notify = func(title, message string) {
			// cache.Notify's signature is fixed (no request scope reaches a
			// stale-fallback callback fired from deep inside internal/cache),
			// so context.Background() is the honest choice at this outermost
			// point rather than threading one through the cache package.
			if err := notify.SendPushover(context.Background(), userKey, apiToken, title, message); err != nil {
				fmt.Fprintf(os.Stderr, "warning: cache notify push failed: %v\n", err)
			}
		}
		if markers, err := statestore.FromEnv().StaleCacheMarkers(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: stale-cache marker store unavailable: %v (alerts will repeat)\n", err)
		} else {
			cache.StaleMarkers = markers
		}
	}
	// Fan every fantasy event out: durable activity-feed record first (its id
	// is what a push payload carries), then APNs, then Pushover during the
	// cutover window. The four operator sends — the cache.Notify block above
	// among them — still call SendPushover directly and deliberately bypass
	// this.
	installNotifyDispatcher()
	// Persist each job's typed result under RUN_ID so the app can render
	// per-job result views (GET /v1/runs/{id}/output).
	installOutputRecorder()
	// Persist optimize's phase transitions under RUN_ID so the app can show a
	// live progress bar (GET /v1/runs/{id}/progress).
	installProgressRecorder()
	return nil
}
