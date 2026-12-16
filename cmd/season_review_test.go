package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/cache"
	"github.com/nixon-commits/rosterbot/internal/lineupapi"
)

// seasonReviewIn runs the command in an empty directory, over local stores.
func seasonReviewIn(t *testing.T, args ...string) error {
	t.Helper()
	for _, k := range []string{"STATE_BUCKET", "ROSTERBOT_USER_ID", "ROSTERBOT_LEAGUE_ID", "FANTRAX_LEAGUE_ID", "FANTRAX_TEAM_ID"} {
		t.Setenv(k, "")
	}
	seasonReviewSeason, seasonReviewOut, seasonReviewThrough = 0, "", ""
	seasonReviewSplit, seasonReviewGate, seasonReviewForce = "", "", false
	t.Cleanup(func() { cache.SetDefaultStore(nil) })
	if err := seasonReviewCmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	seasonReviewCmd.SetContext(context.Background())
	return runSeasonReview(seasonReviewCmd, nil)
}

func TestSeasonReview_WritesTheSixSections(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := lineupapi.NewFileNotificationStore(filepath.Join(".lineup", "notifications")).PutNotification(context.Background(),
		lineupapi.Notification{ID: "n", Kind: "claims", Title: "Claims", CreatedAt: "2026-07-01T12:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join("docs", "review.md")
	if err := seasonReviewIn(t, "--season", "2026", "--out", out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n## "); n != 6 {
		t.Errorf("the file has %d sections, want 6", n)
	}
	// The local cache directory is a store too. The command must not make one.
	if _, err := os.Stat(".cache"); !os.IsNotExist(err) {
		t.Errorf(".cache exists after the run (%v)", err)
	}
}

func TestSeasonReview_Refusals(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("done.md", []byte("decisions"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"existing file", []string{"--out", "done.md"}, "exists"},
		{"bad date", []string{"--through", "Sept 14"}, "--through"},
		{"no data", []string{"--season", "2026"}, "no store has data"},
	} {
		if err := seasonReviewIn(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
	if raw, _ := os.ReadFile("done.md"); string(raw) != "decisions" {
		t.Error("the existing review changed")
	}
}

func TestDefaultReviewSeason(t *testing.T) {
	for day, want := range map[string]int{"2026-10-01": 2026, "2026-12-31": 2026, "2027-01-15": 2026, "2027-04-01": 2027} {
		d, err := time.Parse("2006-01-02", day)
		if err != nil {
			t.Fatal(err)
		}
		if got := defaultReviewSeason(d); got != want {
			t.Errorf("%s: season = %d, want %d", day, got, want)
		}
	}
}
