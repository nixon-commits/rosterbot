package lineupapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// LeagueView is the stores that exist for EACH league of a user: lineups,
// pickups and roster values (design decision D7). The other stores of
// TenantView belong to the original league, so they are not here, and a
// request for another league cannot reach them.
type LeagueView struct {
	Lineups       ObjectStore
	AvailablePool ObjectStore
	RosterValues  ObjectStore
}

// LeagueStores gives the stores of one league that is NOT the original one.
//
// league becomes part of a storage key. Only requireLeagueView may call this,
// and it passes the id from the caller's stored membership, never the id from
// the request. uid is empty for the bearer caller, as in TenantStores.For.
type LeagueStores interface {
	ForLeague(ctx context.Context, uid UserID, league string) (LeagueView, error)
}

// requestedLeague reads league_id and finds it in the caller's memberships.
//
// It gives nil for the original league: with no parameter, or with its id. The
// Lambda does not know FANTRAX_LEAGUE_ID, so the original league is the
// membership with the user's original team, as in AllMemberships.
//
// Every other answer is a league of this caller, or an error that is already
// written. A refusal does not say if the league exists.
func (cfg Config) requestedLeague(w http.ResponseWriter, r *http.Request) (*Membership, bool) {
	ids, given := r.URL.Query()["league_id"]
	if !given {
		return nil, true
	}
	// An empty or a repeated value is a fault in the client. The original
	// league here would be data that the client shows under another name.
	if len(ids) != 1 || ids[0] == "" {
		writeErr(w, http.StatusBadRequest, "league_id must be one league id")
		return nil, false
	}
	if cfg.Users == nil {
		writeErr(w, http.StatusNotImplemented, "user directory not configured")
		return nil, false
	}
	uid := CallerFrom(r.Context()).UserID
	if uid == "" {
		uid = cfg.DefaultTenant
	}
	var u *User
	if uid != "" {
		got, ok, err := cfg.Users.GetUser(r.Context(), uid)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "user directory unavailable")
			return nil, false
		}
		if ok {
			u = got
		}
	}
	if u != nil {
		for _, m := range u.Memberships {
			if m.Platform != PlatformFantrax || m.LeagueID != ids[0] || m.TeamID == "" {
				continue
			}
			if m.TeamID == u.TeamID {
				return nil, true
			}
			return &m, true
		}
	}
	writeErr(w, http.StatusForbidden, "that league is not on your account")
	return nil, false
}

// requireLeagueView gives the stores of the requested league, or writes the
// error. The membership is nil for the original league.
//
// No failure for another league gives the original stores.
func (cfg Config) requireLeagueView(w http.ResponseWriter, r *http.Request) (LeagueView, *Membership, bool) {
	m, ok := cfg.requestedLeague(w, r)
	if !ok {
		return LeagueView{}, nil, false
	}
	if m == nil {
		v, ok := cfg.requireTenantView(w, r)
		return LeagueView{Lineups: v.Lineups, AvailablePool: v.AvailablePool, RosterValues: v.RosterValues}, nil, ok
	}
	if cfg.Leagues == nil {
		writeErr(w, http.StatusNotImplemented, "league stores not configured")
		return LeagueView{}, nil, false
	}
	v, err := cfg.Leagues.ForLeague(r.Context(), CallerFrom(r.Context()).UserID, m.LeagueID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "could not resolve this account's data")
		return LeagueView{}, nil, false
	}
	return v, m, true
}

// handleSetLeaguePreferences records the caller's auto_apply for one Fantrax
// league. It changes no other league.
//
// For the original league it has the same effect as POST /v1/me/preferences.
// For another league the choice is stored, and runs only propose until
// rosterbot-2d8z.2 (ResolveRunTarget).
func (cfg Config) handleSetLeaguePreferences(w http.ResponseWriter, r *http.Request) {
	caller := CallerFrom(r.Context())
	if caller.UserID == "" {
		writeErr(w, http.StatusForbidden, "this endpoint requires a passkey session")
		return
	}
	if cfg.Users == nil {
		writeErr(w, http.StatusNotImplemented, "user directory not configured")
		return
	}
	var body struct {
		AutoApply *bool `json:"auto_apply"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "malformed request")
		return
	}
	// Absent is not false: a body with a wrong key must not change consent.
	if body.AutoApply == nil {
		writeErr(w, http.StatusBadRequest, "auto_apply is required")
		return
	}
	errNoLeague := errors.New("no such league")
	u, err := cfg.mutateUser(r.Context(), caller.UserID, func(u *User) error {
		if !u.SetLeagueAutoApply(r.PathValue("leagueID"), *body.AutoApply) {
			return errNoLeague
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoLeague):
		writeErr(w, http.StatusNotFound, "that league is not on your account")
		return
	case errors.Is(err, errNoSuchUser):
		writeErr(w, http.StatusNotFound, "no such user")
		return
	case err != nil:
		writeErr(w, http.StatusBadGateway, "could not update preferences")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memberships": MembershipsOut(u.AllMemberships())})
}
