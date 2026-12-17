package cmd

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/schedule"
	"github.com/nixon-commits/rosterbot/internal/sleeperdir"
	"github.com/nixon-commits/rosterbot/internal/statestore"
	"github.com/nixon-commits/rosterbot/internal/statestore/layout"
	"github.com/spf13/cobra"
)

var (
	serveAddr   string
	serveDir    string
	serveWebDir string
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the read-only lineup HTTP API locally (GET /v1/lineup/today)",
	Long: `Serve the read-only lineup API over HTTP for local testing before deploy.

It reads the precomputed JSON written by ` + "`optimize --publish-lineup`" + ` (the
same bytes the deployed Lambda serves) — it does NOT run the optimizer or touch
Fantrax. Requires ROSTERBOT_API_TOKEN (bootstrap/break-glass auth) and
ROSTERBOT_SESSION_SECRET (signs passkey login sessions); requests need either
a valid "rosterbot_session" cookie (set by a passkey login) or an
"Authorization: Bearer <token>" header.

It also serves the dashboard's static files (web/dashboard by default) at "/",
same-origin with the API — the same split CloudFront does in production between
its default behavior (static files) and its "/v1/*" behavior (the Lambda API),
so the dashboard's relative "/v1/..." fetches behave identically in both places.
WebAuthn is configured for RPID "localhost" — passkeys work against
http://localhost:8080 in real browsers (Chrome/Safari treat localhost as a
secure context), no HTTPS or mocking required for local testing.

Typical local flow:
  go run . optimize --dry-run --publish-lineup   # writes .lineup/lineup-today.json
  ROSTERBOT_API_TOKEN=test ROSTERBOT_SESSION_SECRET=test-secret go run . serve
  open http://localhost:8080/                    # dashboard: set up a passkey, then log in with it
  curl -H "Authorization: Bearer test" localhost:8080/v1/lineup/today`,
	RunE: runServe,
}

func init() {
	serveCmd.Flags().StringVar(&serveAddr, "addr", ":8080", "address to listen on")
	serveCmd.Flags().StringVar(&serveDir, "dir", ".lineup", "directory holding published lineup JSON")
	serveCmd.Flags().StringVar(&serveWebDir, "web", "web/dashboard", "directory holding the dashboard's static files, served at / (empty to disable)")
	rootCmd.AddCommand(serveCmd)
}

// newServeMux builds the local dev router: "/v1/*" goes to the lineup API
// (bearer-token authenticated, the same handler the deployed Lambda uses), and
// everything else is served as static files from webDir — mirroring the
// CloudFront default-behavior/"/v1/*"-behavior split used in production. An
// empty or missing webDir disables static serving (unmatched paths 404),
// which keeps the pre-dashboard `serve` workflow (curl-only lineup testing)
// working unchanged.
func newServeMux(token string, sessionSecret []byte, lineupDir, webDir string) http.Handler {
	wa, err := lineupapi.NewWebAuthn("localhost", []string{"http://localhost:8080"}, "rosterbot (local)")
	if err != nil {
		// Config is static (RPID/origin are compile-time constants for local
		// dev); a validation failure here means a coding mistake, not a
		// runtime condition callers should handle.
		panic("newServeMux: invalid local WebAuthn config: " + err.Error())
	}

	apiHandler := lineupapi.Handler(lineupapi.Config{
		Token:         token,
		Lineups:       lineupapi.NewFileStore(lineupDir),
		Runs:          lineupapi.NewFileRunStore(lineupDir + "/runs"),
		Notifications: lineupapi.NewFileNotificationStore(lineupDir + "/notifications"),
		Output:        lineupapi.NewFileOutputStore(lineupDir + "/outputs"),
		Progress:      lineupapi.NewFileProgressStore(lineupDir + "/progress"),
		// Tenant directory + enrollment links, both backed by the same local
		// store so `serve` exercises the real authorization path rather than a
		// permissive dev shortcut.
		Users:       lineupapi.NewFileUserStore(lineupDir),
		Enrollments: lineupapi.NewFileUserStore(lineupDir),
		PushDevices: lineupapi.NewFileUserStore(lineupDir),
		Infra:       lineupapi.NewFileInfraStore("."),
		Seasons:     schedule.NewClient(),
		// The Trades artifacts live in their own local dirs (matching their
		// own S3 prefixes) rather than under lineupDir, so `serve` reads
		// exactly what the producers wrote.
		Trades:      lineupapi.NewFileBlobStore(layout.Trades.LocalDir, "trades-"),
		TradeValues: lineupapi.NewFileBlobStore(layout.TradeValues.LocalDir, "tradevalues-"),
		// The Pickups screen's payload, written by the same team-values job.
		AvailablePool: lineupapi.NewFileBlobStore(layout.AvailablePool.LocalDir, "pool-"),
		// The My Team screen's payload, one file per Fantrax team, written by
		// the same job. FANTRAX_TEAM_ID lets the bearer caller — the local curl
		// and Simulator workflow — read the deployment's own roster.
		RosterValues:  lineupapi.NewFileBlobStore(layout.RosterValues.LocalDir, "roster-"),
		DefaultTeamID: os.Getenv("FANTRAX_TEAM_ID"),
		Leagues:       localLeagueStores{lineupDir: lineupDir},
		// Same arrangement for the private reports: projection-site writes
		// .reports/{model,gap,views}.json, and `serve` reads exactly those
		// bytes, so the Projections and Views tabs work locally against the
		// authenticated path rather than a static file the SPA no longer fetches.
		Reports: lineupapi.NewFileBlobStore(layout.Reports.LocalDir, ""),
		// No local cache-dir convention exists in this file (grep -n CacheDir
		// cmd/serve.go turns up nothing), so caching is disabled: every lookup
		// hits Sleeper directly, matching how the other local stores here read
		// straight off disk rather than through a cache.
		SleeperDir:    sleeperdir.New(""),
		WebAuthn:      wa,
		SessionSecret: sessionSecret,
		// Jobs is nil locally: triggering real ECS tasks only makes sense on AWS.
		// POST /v1/jobs/* returns 501 from `serve`.
	})

	mux := http.NewServeMux()
	mux.Handle("/v1/", apiHandler)
	if webDir != "" {
		if _, err := os.Stat(webDir); err == nil {
			mux.Handle("/", http.FileServer(http.Dir(webDir)))
		}
	}
	return mux
}

// localLeagueStores reads the local files of a league that is not the original
// one, where statestore writes them. lineupDir is --dir, as for the original
// league. The user segment is ROSTERBOT_USER_ID's, because a local run writes
// its files for that tenant.
type localLeagueStores struct{ lineupDir string }

func (l localLeagueStores) ForLeague(_ context.Context, _ lineupapi.UserID, league string) (lineupapi.LeagueView, error) {
	if league == "" {
		return lineupapi.LeagueView{}, fmt.Errorf("league stores need a league")
	}
	lineup := layout.Lineup
	lineup.LocalDir = l.lineupDir
	tenant := statestore.Tenant()
	return lineupapi.LeagueView{
		Lineups:       lineupapi.NewFileStore(lineup.LocalDirIn(league, tenant)),
		AvailablePool: lineupapi.NewFileBlobStore(layout.AvailablePool.LocalDirIn(league, tenant), "pool-"),
		RosterValues:  lineupapi.NewFileBlobStore(layout.RosterValues.LocalDirIn(league, tenant), "roster-"),
	}, nil
}

func runServe(cmd *cobra.Command, args []string) error {
	token := os.Getenv("ROSTERBOT_API_TOKEN")
	if token == "" {
		return fmt.Errorf("ROSTERBOT_API_TOKEN is not set — the server needs a bearer token to authenticate requests")
	}
	sessionSecret := os.Getenv("ROSTERBOT_SESSION_SECRET")
	if sessionSecret == "" {
		return fmt.Errorf("ROSTERBOT_SESSION_SECRET is not set — the server needs a secret to sign passkey login sessions")
	}
	if _, err := os.Stat(serveWebDir); err != nil {
		fmt.Printf("serving lineup API on %s (reading %s; jobs disabled locally; dashboard not served: %s not found)\n", serveAddr, serveDir, serveWebDir)
	} else {
		fmt.Printf("serving lineup API + dashboard on %s (reading %s; jobs disabled locally)\n", serveAddr, serveDir)
	}
	return http.ListenAndServe(serveAddr, newServeMux(token, []byte(sessionSecret), serveDir, serveWebDir))
}
