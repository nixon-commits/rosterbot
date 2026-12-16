package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/joho/godotenv"
	"github.com/nixon-commits/rosterbot/internal/cache"
	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/seasonreview"
	"github.com/nixon-commits/rosterbot/internal/statestore"
	"github.com/spf13/cobra"
)

var (
	seasonReviewSeason  int
	seasonReviewOut     string
	seasonReviewThrough string
	seasonReviewSplit   string
	seasonReviewGate    string
	seasonReviewForce   bool
)

var seasonReviewCmd = &cobra.Command{
	Use:   "season-review",
	Short: "Write the end-of-season review from the durable stores",
	Long: `Reads the durable stores and writes the season review as markdown, with six
sections: lineup efficiency against the league, rank skill of each projection
system, the recency replay command, the games-started gate, the hourly cadence,
and runs, alerts and cost.

The command only reads. It does not log in to Fantrax, it does not write to a
store, and it runs in the off-season. The stores are on S3 when STATE_BUCKET is
set, and in the local directories if not. A section with no data says so.

Run it four or more days after the final, when the last roster snapshots no
longer change. FANTRAX_LEAGUE_ID and FANTRAX_TEAM_ID must name the season's own
league. A renewed league has new IDs, so after a year rollover give the old ones.
See docs/season-review.md.`,
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          runSeasonReview,
}

func init() {
	f := seasonReviewCmd.Flags()
	f.IntVar(&seasonReviewSeason, "season", 0, "season year (default: this year, or last year before April)")
	f.StringVar(&seasonReviewOut, "out", "", "file to write (default: standard output)")
	f.StringVar(&seasonReviewThrough, "through", "", "last day to count, YYYY-MM-DD (default: the last day of the season)")
	f.StringVar(&seasonReviewSplit, "capture-split", "", "report pitcher bias before and from this day, YYYY-MM-DD, when the capture hour changed in the season")
	f.StringVar(&seasonReviewGate, "gate-from", "", "first day of the games-started gate section, YYYY-MM-DD (default: the season start)")
	f.BoolVar(&seasonReviewForce, "force", false, "replace the --out file if it exists")
	rootCmd.AddCommand(seasonReviewCmd)
}

// defaultReviewSeason is the season that a review made today is about. A
// season ends in September, so a run before April is about the last year.
func defaultReviewSeason(today time.Time) int {
	if today.Month() < time.April {
		return today.Year() - 1
	}
	return today.Year()
}

func runSeasonReview(cmd *cobra.Command, _ []string) error {
	// initApp is not used: it logs in to Fantrax. initShared is not used
	// either: it installs the notifiers and the recorders, and this command
	// must not send or record anything.
	_ = godotenv.Load()
	if err := checkRunLeague(cmd); err != nil {
		return err
	}

	opts := seasonreview.Options{Season: seasonReviewSeason, TeamID: os.Getenv("FANTRAX_TEAM_ID"), Now: time.Now().UTC()}
	if opts.Season == 0 {
		opts.Season = defaultReviewSeason(todayET())
	}
	for _, d := range []struct {
		flag, value string
		into        *time.Time
	}{
		{"through", seasonReviewThrough, &opts.Through},
		{"capture-split", seasonReviewSplit, &opts.CaptureSplit},
		{"gate-from", seasonReviewGate, &opts.GateFrom},
	} {
		if d.value == "" {
			continue
		}
		t, err := time.Parse("2006-01-02", d.value)
		if err != nil {
			return fmt.Errorf("--%s: %q is not a YYYY-MM-DD date", d.flag, d.value)
		}
		*d.into = t
	}
	// A committed review has text and decisions that this command cannot
	// write again, so the check comes before the reads.
	if seasonReviewOut != "" && !seasonReviewForce {
		if _, err := os.Stat(seasonReviewOut); err == nil {
			return fmt.Errorf("%s exists: use a different --out, or --force to replace it", seasonReviewOut)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	src, err := seasonReviewSources(opts.Season, opts.TeamID)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "season-review: reading the %d stores. A complete season on S3 takes some minutes.\n", opts.Season)
	review := seasonreview.Build(cmd.Context(), src, opts)
	if review.Empty() {
		return errors.New("season-review: no store has data for this season. Set STATE_BUCKET and ROSTERBOT_USER_ID to read the deployment")
	}
	var buf bytes.Buffer
	if err := seasonreview.Render(&buf, review); err != nil {
		return err
	}
	if seasonReviewOut == "" {
		_, err := cmd.OutOrStdout().Write(buf.Bytes())
		return err
	}
	if err := os.MkdirAll(filepath.Dir(seasonReviewOut), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(seasonReviewOut, buf.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Wrote the %d season review to %s\n", opts.Season, seasonReviewOut)
	return nil
}

// seasonReviewSources opens the read half of each store. A store that does not
// open is an error, not an absent section: a wrong bucket or a missing
// permission must not look like a season with no data.
func seasonReviewSources(season int, teamID string) (seasonreview.Sources, error) {
	st := statestore.FromEnv()
	src := seasonreview.Sources{SnapshotDir: backtestSnapshotDir}
	fail := func(what string, err error) (seasonreview.Sources, error) {
		return seasonreview.Sources{}, fmt.Errorf("open %s: %w", what, err)
	}

	base, err := st.CacheStore()
	if err != nil {
		return fail("cache store", err)
	}
	if base == nil {
		base = cache.NewFileStore(cacheDir)
	}
	ro := cache.NewReadOnlyStore(base, fantrax.StoredAtAnyAge)
	cache.SetDefaultStore(ro)
	if leagueID := os.Getenv("FANTRAX_LEAGUE_ID"); leagueID != "" {
		lg, err := fantrax.NewStoredClient(leagueID, teamID, season, ro)
		if err != nil {
			return fail("stored Fantrax data", err)
		}
		src.League = lg
	} else {
		fmt.Fprintln(os.Stderr, "season-review: FANTRAX_LEAGUE_ID is not set, so the league sections have no data")
	}

	if src.Grades, err = st.AnalysisReader(); err != nil {
		return fail("analysis store", err)
	}
	if src.Gaps, err = st.LineupGapReader(); err != nil {
		return fail("lineup gap store", err)
	}
	if src.Snapshots, err = st.SnapshotStore(); err != nil {
		return fail("snapshot store", err)
	}
	if src.Runs, err = st.RunHistory(); err != nil {
		return fail("run ledger", err)
	}
	if src.Notifications, err = st.NotificationHistory(); err != nil {
		return fail("notification feed", err)
	}
	if src.Lister, err = st.Listing(); err != nil {
		return fail("bucket listing", err)
	}
	src.RunsPrefix, src.FeedPrefix = st.HistoryPrefixes()
	return src, nil
}
