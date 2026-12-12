package lineupapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"
)

// The year rollover (docs/year-rollover.md).
//
// A renewed Fantrax league is a NEW league: a new league id, and a new id for
// every team in it. Once the deployment's FANTRAX_LEAGUE_ID moves to the new
// league, every tenant's stored team is last season's, and nothing else can
// repair that:
//
//   - connect VERIFIES a named team against MyTeamIDs, so it answers
//     team_not_owned and demotes the tenant to needs_reconnect, telling them to
//     fix credentials that are fine;
//   - a tenant who re-enters credentials gets the same answer, because
//     handleConnect copies the PROFILE's team onto the record it verifies;
//   - SetTeam refuses a reassignment, because ClaimTeam never releases the old
//     claim.
//
// RolloverTenant is the deliberate release those refusals point at, applied to
// the one situation where it is always right. It does not choose the new team:
// it clears the old one and re-runs connect on the credentials already stored,
// and connect's DISCOVERY branch (proveTeam with no named team) adopts the one
// team Fantrax says those credentials control in the new league. Ownership is
// still proven, never asserted. Several owned teams still end in
// ambiguous_team and the tenant's own choice.

// ErrRolloverInFlight is returned when a connect run is already pending (or
// cooling down) for the tenant: re-launching would race it.
var ErrRolloverInFlight = errors.New("a connect run is in flight for this tenant")

// RolloverResult says what RolloverTenant did.
type RolloverResult struct {
	// Released is every team id released: the connection record's and the
	// profile's, which can differ (an admin assignment the tenant never
	// connected to). Empty when the tenant held none.
	Released []string `json:"released_teams"`

	// RunID is the connect run launched to discover the new team. Empty when
	// the tenant has no stored credentials: they have never connected, and
	// their own first connect will discover the team now that none is named.
	RunID string `json:"run_id,omitempty"`
}

// RolloverTenant releases a tenant's last-season team and re-runs connect so
// it discovers this season's.
//
// Order matters, and each step leaves a recoverable state if the next fails:
//
//  1. The connection goes to pending with no team FIRST. From that write on,
//     AuthorizeRun refuses the tenant's scheduled jobs (not_verified) instead
//     of granting last season's team against this season's league. A lost
//     version race returns ErrConnectionConflict and changes nothing: like
//     every connection writer except handleConnect, this one abstains rather
//     than re-applying a verdict over a record it did not read.
//  2. The profile's team and the claims are released. A failure here leaves
//     the record pending and the old claim held; a retry after
//     connectInFlightWindow finishes it.
//  3. connect is launched AS THE TENANT. The caller argument sets the task's
//     ROSTERBOT_USER_ID and so the S3 prefixes it writes under (see
//     handleConnect): launching it as the admin would put the tenant's fresh
//     session cookie under the admin's prefix.
func RolloverTenant(ctx context.Context, users UserStore, conns ConnectionStore,
	jobs JobRunner, id UserID, now time.Time) (RolloverResult, error) {
	var res RolloverResult
	u, ok, err := users.GetUser(ctx, id)
	if err != nil {
		return res, err
	}
	if !ok {
		return res, errNoSuchUser
	}
	conn, cok, err := conns.GetConnection(ctx, id)
	if err != nil {
		return res, err
	}
	if cok {
		if msg := connectInFlightRefusal(conn); msg != "" {
			return res, fmt.Errorf("%w: %s", ErrRolloverInFlight, msg)
		}
	}

	connTeam := ""
	if cok {
		connTeam = conn.TeamID
	}
	for _, t := range []string{connTeam, u.TeamID} {
		if t != "" && !slices.Contains(res.Released, t) {
			res.Released = append(res.Released, t)
		}
	}

	stored := cok && len(conn.CredsCiphertext) > 0
	if cok {
		next := *conn
		next.TeamID = ""
		next.OwnedTeams = nil
		next.LastError = ""
		next.UpdatedAt = now.UTC()
		if stored {
			next.Status = ConnPending
		}
		if err := conns.PutConnection(ctx, &next); err != nil {
			return res, err
		}
	}

	for _, t := range res.Released {
		if err := users.ReleaseTeam(ctx, id, t); err != nil {
			return res, fmt.Errorf("release team %s: %w", t, err)
		}
	}

	if !stored {
		return res, nil
	}
	res.RunID, err = jobs.Run(ctx, id, []string{"connect", "--user", string(id)})
	if err != nil {
		return res, fmt.Errorf("launch connect: %w", err)
	}
	return res, nil
}

// handleTenantRollover is POST /v1/tenants/{id}/rollover, the admin control for
// RolloverTenant. It sits under /v1/tenants/ and so behind adminOnlyRoutes.
func (cfg Config) handleTenantRollover(w http.ResponseWriter, r *http.Request) {
	if cfg.Users == nil || cfg.Connections == nil || cfg.Jobs == nil {
		writeErr(w, http.StatusNotImplemented, "rollover needs the user directory, connections and jobs")
		return
	}
	id := UserID(r.PathValue("id"))
	res, err := RolloverTenant(r.Context(), cfg.Users, cfg.Connections, cfg.Jobs, id, time.Now())
	switch {
	case err == nil:
	case errors.Is(err, errNoSuchUser):
		writeErr(w, http.StatusNotFound, "no such user")
		return
	case errors.Is(err, ErrRolloverInFlight):
		writeErr(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, ErrConnectionConflict):
		writeErr(w, http.StatusConflict, "the connection changed while the rollover was running; try again")
		return
	default:
		writeErr(w, http.StatusBadGateway, "rollover failed: "+err.Error())
		return
	}
	status := http.StatusOK
	if res.RunID != "" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, struct {
		ID UserID `json:"id"`
		RolloverResult
	}{id, res})
}
