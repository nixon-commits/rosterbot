package lineupapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

// TodayKey is the object key (storage-adapter relative) for the most recent
// APPLIED lineup — what is actually set on Fantrax. Producers also publish
// under the date string; the handler serves "today" and, separately, "preview".
const TodayKey = "today"

// PreviewKey is the object key for the most recent lineup a DRY RUN computed
// but did not apply. It exists because a dry run must not overwrite TodayKey:
// doing so would make GET /v1/lineup/today describe a roster that was never
// set, and would let one member ticking "Dry run" in the app's Functions form
// replace their real applied-lineup snapshot with a hypothetical one.
//
// Splitting the key rather than adding a flag to one key keeps GET
// /v1/lineup/today's meaning exactly as it was, so the web dashboard needs no
// change to stay truthful.
const PreviewKey = "preview"

// defaultRunsLimit caps how many runs GET /v1/runs returns by default.
const defaultRunsLimit = 25

// ObjectStore is the read side for published lineups: fetch the bytes for a key.
// ok=false means "not found" (404), err means a backend failure (502).
type ObjectStore interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
}

// Config wires the handler's dependencies. Lineups is required; Runs, Jobs, and
// Notifications are optional (nil -> those routes return 501, e.g. local `serve`
// has no ECS so Jobs is nil).
type Config struct {
	Token         string
	Lineups       ObjectStore
	Runs          RunStore
	Jobs          JobRunner
	Notifications NotificationStore
	Output        OutputStore
	Progress      ProgressStore
	Infra         InfraLister
	// Seasons gives GET /v1/infra the bounds of the baseball season. Nil is
	// valid: the page then judges every artifact as if it is in season.
	Seasons       SeasonSource
	Trades        ObjectStore
	TradeValues   ObjectStore
	AvailablePool ObjectStore
	RosterValues  ObjectStore
	Reports       ObjectStore

	// Tenants resolves the eight stores above PER CALLER. When set it wins;
	// the flat fields then serve only `rosterbot serve` and the tests, which
	// have one tenant by construction.
	//
	// It exists because those fields were bound once at Lambda cold start from
	// ROSTERBOT_USER_ID while no route consulted who was asking, so every
	// signed-in user read the operator's data — the read half of the fan-out
	// that crq.11 left undone.
	Tenants TenantStores

	// Leagues gives the stores of a league that is not the original one, for
	// the routes that take league_id. Nil answers 501 for such a league. The
	// original league never uses it.
	Leagues LeagueStores

	// DefaultTenant stands in for the bearer-token caller, which has no UserID
	// by construction, wherever a route needs a PERSON rather than a store:
	// the Lambda sets it from ROSTERBOT_USER_ID, matching tenantStores.For.
	// DefaultTeamID is the last resort behind it (FANTRAX_TEAM_ID, set by
	// `serve`), so a local run answers the bearer with the deployment's roster.
	DefaultTenant UserID
	DefaultTeamID string

	// Users and Enrollments back multi-tenant auth (rosterbot-crq.10). Users
	// is what a session's subject resolves against; without it every session
	// is refused, which is deliberate -- see resolveCaller.
	//
	// The bearer token path reads NEITHER, so a deployment with these nil (or
	// with DynamoDB unreachable) is still reachable by an operator holding the
	// token. That is the recovery path for every failure in this layer.
	Users       UserStore
	Enrollments EnrollmentStore

	// SignupMaxUnproven caps how many accounts POST /v1/signup may have
	// outstanding that hold no proven Fantrax team. Zero means
	// defaultSignupMaxUnproven. See signup.go.
	SignupMaxUnproven int

	// PushDevices is the APNs device registry behind /v1/push/devices. Nil
	// answers 501, matching the other optional stores; production wires the
	// same DynamoDB store as Users, `serve` the same file store.
	PushDevices PushDeviceStore

	// SleeperDir backs GET /v1/sleeper/leagues. Nil answers 501, matching the
	// other optional dependencies; production and `serve` both wire the
	// internal/sleeperdir adapter.
	SleeperDir SleeperDirectory

	// Connections and Sealer back POST /v1/connect. Sealer is the ENCRYPT-ONLY
	// half (see credentials.go): this config never holds an Opener, so no
	// handler can read a tenant's Fantrax password back — which is exactly why
	// verification is asynchronous rather than inline.
	Connections ConnectionStore
	Sealer      Sealer

	// ConnectLaunches keeps the deployment-wide count behind the connect
	// ceiling (connectlaunches.go). If it is nil, an account with no proven
	// team cannot connect: a ceiling that is not wired must not read as one
	// that is not reached.
	ConnectLaunches ConnectLaunchStore

	WebAuthn      *webauthn.WebAuthn
	SessionSecret []byte
}

// Handler builds the full read/trigger API router. Every route requires
// either a valid session cookie (the everyday passkey-login path) or the
// legacy bearer token (break-glass / CLI use) — except /v1/auth/*, where each
// handler gates itself: login is open, register accepts session-or-token,
// and passkey management (list/revoke) requires a session only — and
// POST /v1/signup, which is open by design and bounded in signup.go.
//
// The table below is EXHAUSTIVE, and TestHandlerDocListsEveryRoute pins it to
// the registrations rather than trusting anyone to keep it current. It was
// hand-maintained until rosterbot-w200 and had drifted badly: twelve live
// routes were simply absent (all five tenant-management verbs, the /v1/connect
// pair, the whole push-device registry, /v1/jobs, /v1/notifications and two
// run sub-resources), and four more hid inside a "POST /v1/auth/*" wildcard
// that read as coverage. Deleting the table and pointing at the code was the
// other option on the table; it buys the same immunity by having nothing left
// to be wrong about, which costs the reader the one map of this file that fits
// on a screen. A checked table keeps the map and cannot go stale.
//
//	GET    /v1/lineup/today                      -> the applied lineup, as the last run left it
//	GET    /v1/lineup/preview                    -> the lineup a dry run computed but did not apply
//	GET    /v1/runs                              -> run ledger, newest first
//	GET    /v1/runs/{id}                         -> one run plus its log tail
//	GET    /v1/runs/{id}/output                  -> that run's captured stdout document
//	GET    /v1/runs/{id}/progress                -> live phase progress for a run
//	GET    /v1/notifications                     -> the caller's activity feed
//	GET    /v1/jobs                              -> the jobs this caller is allowed to launch
//	GET    /v1/infra                             -> live state-bucket health (listed on demand)
//	GET    /v1/trades                            -> pending trade offers, HKB-valued
//	GET    /v1/trades/values                     -> league player/pick values table
//	GET    /v1/pool/available                    -> unowned players with HKB value + 30d momentum
//	GET    /v1/roster/values                     -> the caller's own roster with HKB value + 30d momentum
//	GET    /v1/reports/{name}                    -> private dashboard report (model|gap|views)
//	POST   /v1/jobs/{name}                       -> launch a job (async), 202
//	GET    /v1/me                                -> the caller's own profile + Fantrax status
//	DELETE /v1/me                                -> delete the caller's own account (members only), 204
//	GET    /v1/sleeper/leagues                   -> discover a Sleeper account's leagues by username
//	GET    /v1/memberships                       -> the caller's own leagues
//	POST   /v1/memberships                       -> add a Sleeper league
//	DELETE /v1/memberships/{platform}/{leagueID} -> remove a Sleeper league
//	POST   /v1/memberships/fantrax/{leagueID}/preferences -> set auto_apply for one Fantrax league
//	GET    /v1/tenants                           -> every tenant (admin only)
//	POST   /v1/tenants/invite                    -> mint an enrollment link for a new tenant
//	POST   /v1/tenants/{id}/status               -> park or reactivate a tenant
//	POST   /v1/tenants/{id}/auto-apply           -> operator kill switch for auto-apply
//	POST   /v1/tenants/{id}/team                 -> bind a Fantrax team to a tenant
//	POST   /v1/tenants/{id}/rollover             -> year rollover: release last season's team, re-run connect to discover the new one
//	POST   /v1/tenants/{id}/recovery             -> mint a re-enrollment link for an existing tenant
//	DELETE /v1/tenants/{id}                      -> delete a tenant, releasing its email/team claims
//	GET    /v1/tenants/{id}/runs                 -> that tenant's full run ledger (admin drill-down)
//	GET    /v1/tenants/{id}/runs/{runID}         -> that tenant's detail for one run (log tail, connect verdict)
//	GET    /v1/tenants/{id}/runs/{runID}/output  -> that tenant's captured stdout for one run
//	POST   /v1/me/preferences                    -> update the caller's own auto_apply
//	POST   /v1/signup                            -> create an account with no invite (unauthenticated, capped), 201
//	POST   /v1/connect                           -> store sealed Fantrax credentials
//	GET    /v1/connect                           -> Fantrax connection status
//	POST   /v1/push/devices                      -> register an APNs device
//	GET    /v1/push/devices                      -> the caller's registered devices
//	DELETE /v1/push/devices/{id}                 -> revoke one device
//	POST   /v1/auth/register/begin               -> start passkey enrollment (link or session)
//	POST   /v1/auth/register/finish              -> complete enrollment, store the credential
//	POST   /v1/auth/login/begin                  -> start a discoverable login
//	POST   /v1/auth/login/finish                 -> complete login, mint the session cookie
//	GET    /v1/auth/passkeys                     -> list the caller's passkeys
//	POST   /v1/auth/passkeys/{id}/name           -> rename one passkey
//	DELETE /v1/auth/passkeys/{id}                -> revoke one passkey
//	POST   /v1/auth/logout                       -> clear the session cookie
func Handler(cfg Config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/lineup/today", cfg.handleLineup)
	mux.HandleFunc("GET /v1/lineup/preview", cfg.handleLineupPreview)
	mux.HandleFunc("GET /v1/runs", cfg.handleRuns)
	mux.HandleFunc("GET /v1/runs/{id}", cfg.handleRunDetail)
	mux.HandleFunc("GET /v1/runs/{id}/output", cfg.handleRunOutput)
	mux.HandleFunc("GET /v1/runs/{id}/progress", cfg.handleRunProgress)
	mux.HandleFunc("GET /v1/notifications", cfg.handleNotifications)
	mux.HandleFunc("GET /v1/jobs", cfg.handleJobs)
	mux.HandleFunc("GET /v1/infra", cfg.handleInfra)
	mux.HandleFunc("GET /v1/trades", cfg.handleTrades)
	mux.HandleFunc("GET /v1/trades/values", cfg.handleTradeValues)
	mux.HandleFunc("GET /v1/pool/available", cfg.handleAvailablePool)
	mux.HandleFunc("GET /v1/roster/values", cfg.handleRosterValues)
	mux.HandleFunc("GET /v1/reports/{name}", cfg.handleReport)
	mux.HandleFunc("POST /v1/jobs/{name}", cfg.handleJob)
	mux.HandleFunc("GET /v1/me", cfg.handleMe)
	mux.HandleFunc("DELETE /v1/me", cfg.handleDeleteMe)
	mux.HandleFunc("GET /v1/sleeper/leagues", cfg.handleSleeperLeagues)
	mux.HandleFunc("GET /v1/memberships", cfg.handleListMemberships)
	mux.HandleFunc("POST /v1/memberships", cfg.handleAddMembership)
	mux.HandleFunc("DELETE /v1/memberships/{platform}/{leagueID}", cfg.handleDeleteMembership)
	mux.HandleFunc("POST /v1/memberships/fantrax/{leagueID}/preferences", cfg.handleSetLeaguePreferences)
	mux.HandleFunc("GET /v1/tenants", cfg.handleTenants)
	// Tenant management (rosterbot-2twx). All under /v1/tenants/, which the
	// adminOnlyRoutes prefix gates as a unit; TestTenantStatus_MemberForbidden
	// pins that the prefix actually reaches them.
	mux.HandleFunc("POST /v1/tenants/invite", cfg.handleTenantInvite)
	mux.HandleFunc("POST /v1/tenants/{id}/status", cfg.handleSetTenantStatus)
	mux.HandleFunc("POST /v1/tenants/{id}/auto-apply", cfg.handleSetTenantAutoApply)
	mux.HandleFunc("POST /v1/tenants/{id}/team", cfg.handleSetTenantTeam)
	mux.HandleFunc("POST /v1/tenants/{id}/rollover", cfg.handleTenantRollover)
	mux.HandleFunc("POST /v1/tenants/{id}/recovery", cfg.handleTenantRecovery)
	mux.HandleFunc("DELETE /v1/tenants/{id}", cfg.handleDeleteTenant)
	// Admin drill-down (rosterbot-f0th, following the bounded row summary
	// rosterbot-nejq put on GET /v1/tenants): the full ledger for one tenant,
	// one of their runs' detail (log tail, exit code, connect verdict —
	// rosterbot-iymz), and that run's captured output. NESTED under
	// /v1/tenants/{id}/ so the adminOnlyRoutes prefix reaches them the same
	// way it reaches the rest of this block — see TestTenantRuns_MemberForbidden,
	// TestTenantRun_MemberForbidden and TestTenantRunOutput_MemberForbidden.
	mux.HandleFunc("GET /v1/tenants/{id}/runs", cfg.handleTenantRuns)
	mux.HandleFunc("GET /v1/tenants/{id}/runs/{runID}", cfg.handleTenantRun)
	mux.HandleFunc("GET /v1/tenants/{id}/runs/{runID}/output", cfg.handleTenantRunOutput)
	mux.HandleFunc("POST /v1/me/preferences", cfg.handleSetPreferences)
	// Self-serve signup. Registered like any other route, but REACHED without
	// a caller: see the gate at the bottom of this function.
	mux.HandleFunc("POST /v1/signup", cfg.handleSignup)
	mux.HandleFunc("POST /v1/connect", cfg.handleConnect)
	mux.HandleFunc("GET /v1/connect", cfg.handleConnectStatus)
	// APNs device registry. Session-gated like everything else here, and each
	// handler additionally refuses the bearer token: a device registration
	// must be attributable to a person (see pushCaller).
	mux.HandleFunc("POST /v1/push/devices", cfg.handleRegisterPushDevice)
	mux.HandleFunc("GET /v1/push/devices", cfg.handleListPushDevices)
	mux.HandleFunc("DELETE /v1/push/devices/{id}", cfg.handleRevokePushDevice)

	// Auth routes gate themselves (open login, session-or-token register,
	// session-only passkey management in Task 5) instead of the blanket
	// cfg.authorize check below.
	mux.HandleFunc("POST /v1/auth/register/begin", cfg.handleAuthRegisterBegin)
	mux.HandleFunc("POST /v1/auth/register/finish", cfg.handleAuthRegisterFinish)
	mux.HandleFunc("POST /v1/auth/login/begin", cfg.handleAuthLoginBegin)
	mux.HandleFunc("POST /v1/auth/login/finish", cfg.handleAuthLoginFinish)
	mux.HandleFunc("GET /v1/auth/passkeys", cfg.handleListPasskeys)
	mux.HandleFunc("POST /v1/auth/passkeys/{id}/name", cfg.handleRenamePasskey)
	mux.HandleFunc("DELETE /v1/auth/passkeys/{id}", cfg.handleRevokePasskey)
	mux.HandleFunc("POST /v1/auth/logout", cfg.handleLogout)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// TWO things skip cfg.authorize, and the list is closed. /v1/auth/*
		// gates itself per handler. /v1/signup is the ONLY tenant-creating
		// route reachable with no caller at all — an exact path, never a
		// prefix, so nothing registered beneath it later inherits the bypass.
		// What bounds it lives in signup.go: a cap on unproven signup
		// accounts and a cleanup of abandoned ones; what an account it makes
		// can DO is bounded by AuthorizeRun (no connection record, no run).
		// Being absent from adminOnlyRoutes is NOT what makes a route public:
		// that list only separates members from admins.
		if strings.HasPrefix(r.URL.Path, "/v1/auth/") || r.URL.Path == signupPath {
			mux.ServeHTTP(w, r)
			return
		}
		caller, ok := cfg.authorize(w, r)
		if !ok {
			return // authorize already wrote the status
		}
		mux.ServeHTTP(w, r.WithContext(withCaller(r.Context(), caller)))
	})
}

func (cfg Config) handleLineup(w http.ResponseWriter, r *http.Request) {
	view, _, ok := cfg.requireLeagueView(w, r)
	if !ok {
		return
	}
	serveBlob(w, r, view.Lineups, TodayKey, "lineup")
}

// handleLineupPreview serves the lineup a dry run computed without applying.
// 404 is the ordinary answer — most accounts have never run one — so the client
// treats absence as "no preview", not as an error.
func (cfg Config) handleLineupPreview(w http.ResponseWriter, r *http.Request) {
	view, _, ok := cfg.requireLeagueView(w, r)
	if !ok {
		return
	}
	serveBlob(w, r, view.Lineups, PreviewKey, "lineup preview")
}

func (cfg Config) handleRuns(w http.ResponseWriter, r *http.Request) {
	view, ok := cfg.requireTenantView(w, r)
	if !ok {
		return
	}
	if view.Runs == nil {
		writeErr(w, http.StatusNotImplemented, "run ledger not configured")
		return
	}
	limit := defaultRunsLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	runs, err := view.Runs.List(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "run ledger unavailable")
		return
	}
	if runs == nil {
		runs = []Run{}
	}
	writeJSON(w, http.StatusOK, RunsResponse{Runs: cfg.annotateConnectRuns(r.Context(), runs)})
}

func (cfg Config) handleRunDetail(w http.ResponseWriter, r *http.Request) {
	view, ok := cfg.requireTenantView(w, r)
	if !ok {
		return
	}
	if view.Runs == nil {
		writeErr(w, http.StatusNotImplemented, "run ledger not configured")
		return
	}
	id := r.PathValue("id")
	detail, ok, err := view.Runs.Get(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "run ledger unavailable")
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "run not found")
		return
	}
	// Copied before annotating: the store may hand back a pointer into state it
	// retains. RunDetail embeds Run, so the detail view costs exactly what the
	// list view does — one connection read — and a detail-only or list-only fix
	// would leave the other screen contradicting itself.
	out := *detail
	if lr := cfg.lastConnectRun(r.Context(), []Run{out.Run}); lr != nil {
		applyConnectOutcome(&out.Run, lr)
	}
	writeJSON(w, http.StatusOK, out)
}

func (cfg Config) handleRunOutput(w http.ResponseWriter, r *http.Request) {
	view, ok := cfg.requireTenantView(w, r)
	if !ok {
		return
	}
	if view.Output == nil {
		writeErr(w, http.StatusNotImplemented, "run output not configured")
		return
	}
	id := r.PathValue("id")
	data, ok, err := view.Output.GetOutput(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "run output unavailable")
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "no output for run")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// handleRunProgress serves the raw stored progress bytes for a run — an
// internal/progress.Snapshot (phase/pct/phases) written by the progress
// recorder. The bytes are passed through untouched (never decoded here), so
// progress.Snapshot is the single source of truth for the wire shape.
func (cfg Config) handleRunProgress(w http.ResponseWriter, r *http.Request) {
	view, ok := cfg.requireTenantView(w, r)
	if !ok {
		return
	}
	if view.Progress == nil {
		writeErr(w, http.StatusNotImplemented, "run progress not configured")
		return
	}
	id := r.PathValue("id")
	data, ok, err := view.Progress.GetProgress(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "run progress unavailable")
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "no progress for run")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (cfg Config) handleNotifications(w http.ResponseWriter, r *http.Request) {
	view, ok := cfg.requireTenantView(w, r)
	if !ok {
		return
	}
	if view.Notifications == nil {
		writeErr(w, http.StatusNotImplemented, "activity feed not configured")
		return
	}
	limit := defaultRunsLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	notifs, err := view.Notifications.List(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "activity feed unavailable")
		return
	}
	if notifs == nil {
		notifs = []Notification{}
	}
	writeJSON(w, http.StatusOK, NotificationsResponse{Notifications: notifs})
}

// handleJobs returns the job schema (GET /v1/jobs) so the app can render forms.
// Static — available even when Jobs (the runner) isn't wired.
func (cfg Config) handleJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, JobsResponse{Jobs: JobSpecList()})
}

func (cfg Config) handleJob(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	// AUTHORIZATION BEFORE CONFIGURATION. League-wide jobs act on the league or
	// the deployment rather than on one team, and every run costs real money on
	// someone else's behalf, so only an admin may launch them; a member may
	// still launch jobs scoped to their own tenant. The check lives here rather
	// than in the path allowlist because it depends on the job NAME, which is a
	// path value and not a prefix.
	//
	// It deliberately precedes the nil-runner check below. Ordering them the
	// other way answers "job runner not configured" to a caller who was never
	// entitled to ask — a small disclosure on its own, and the wrong habit in a
	// handler whose job is to decide who may spend money.
	if leagueWideJobs[name] && !CallerFrom(r.Context()).IsAdmin() {
		writeErr(w, http.StatusForbidden, "job "+name+" is league-wide; admin only")
		return
	}

	if cfg.Jobs == nil {
		writeErr(w, http.StatusNotImplemented, "job runner not configured")
		return
	}

	// Optional JSON body { "params": { ... } }. An empty/absent body means
	// "use defaults"; a malformed body just yields no params (defaults too).
	var body struct {
		Params map[string]string `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	args, ok, err := BuildJobArgs(name, body.Params)
	if !ok {
		writeErr(w, http.StatusBadRequest, "unknown job: "+name+" (valid: "+strings.Join(JobNames(), ", ")+")")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// view.Runs, not cfg.Runs: the duplicate guard has to ask about THIS
	// caller's runs. Reading the configured store was harmless only while every
	// launch was operator-scoped — with per-tenant launches it would let one
	// tenant's run block another's, and hide a member's run from the guard
	// entirely.
	view, ok := cfg.requireTenantView(w, r)
	if !ok {
		return
	}
	if run := inFlightRun(r.Context(), view.Runs, name, time.Now()); run != nil {
		writeErr(w, http.StatusConflict, "job "+name+" is already running (run "+run.ID+", started "+run.StartedAt+")")
		return
	}
	id, runErr := cfg.Jobs.Run(r.Context(), CallerFrom(r.Context()).UserID, args)
	if runErr != nil {
		writeErr(w, http.StatusBadGateway, "could not start job")
		return
	}
	writeJSON(w, http.StatusAccepted, JobResponse{
		ID:      id,
		Command: commandString(args),
		Status:  "RUNNING",
	})
}

// authorized reports whether the request carries the expected bearer token.
// A constant-time compare avoids leaking the token via response timing; an
// empty server token (misconfiguration) rejects everything.
func authorized(r *http.Request, token string) bool {
	if token == "" {
		return false
	}
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, prefix) {
		return false
	}
	got := strings.TrimPrefix(h, prefix)
	return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr must go through the encoder, not string concatenation. msg is not
// always a literal: handleJobRun passes BuildJobArgs' error straight through,
// and that error interpolates the caller's own param value (jobs.go's
// "invalid period: %s"). A value containing a double quote used to escape the
// string it was pasted into — at best a malformed body the dashboard cannot
// parse, at worst arbitrary extra keys injected into the error object
// (rosterbot-w200).
func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, struct {
		Error string `json:"error"`
	}{msg})
}
