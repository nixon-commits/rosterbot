package lineupapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// launchSnapshot records each connect launch, and what the connection store
// held at that moment, so a test can assert ORDER: the record must already be
// pending and teamless when connect starts.
type launchSnapshot struct {
	conns    *memConnections
	callers  []UserID
	commands [][]string
	atLaunch []FantraxConnection
	err      error
}

func (l *launchSnapshot) Run(_ context.Context, caller UserID, command []string) (string, error) {
	if l.err != nil {
		return "", l.err
	}
	l.callers = append(l.callers, caller)
	l.commands = append(l.commands, command)
	if l.conns.conn != nil {
		l.atLaunch = append(l.atLaunch, *l.conns.conn)
	}
	return "run-1", nil
}

// rolloverFixture is a verified tenant "bob" on last season's team, plus an
// admin. conn is nil for a tenant who never connected.
func rolloverFixture(t *testing.T, conn *FantraxConnection) (http.Handler, []byte, *FileUserStore, *memConnections, *launchSnapshot) {
	t.Helper()
	ctx := context.Background()
	users := NewFileUserStore(t.TempDir())
	for _, u := range []*User{
		{ID: "admin1", Email: "op@e.test", Role: RoleAdmin, Status: UserActive},
		{ID: "bob", Email: "bob@e.test", Role: RoleMember, Status: UserActive},
	} {
		if err := users.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := users.ClaimTeam(ctx, "bob", "team-2026"); err != nil {
		t.Fatal(err)
	}
	conns := &memConnections{conn: conn}
	jobs := &launchSnapshot{conns: conns}
	secret := []byte("s")
	h := Handler(Config{Users: users, Enrollments: users, SessionSecret: secret,
		WebAuthn: testWebAuthn(t), Connections: conns, Jobs: jobs})
	return h, secret, users, conns, jobs
}

func verifiedBob() *FantraxConnection {
	return &FantraxConnection{
		UserID: "bob", TeamID: "team-2026", Status: ConnVerified,
		CredsCiphertext: []byte("sealed-creds"), FXRMCiphertext: []byte("sealed-fxrm"),
		UpdatedAt: time.Now().Add(-48 * time.Hour),
	}
}

func TestTenantRollover_ReleasesLastSeasonAndRelaunchesConnectAsTheTenant(t *testing.T) {
	h, secret, users, conns, jobs := rolloverFixture(t, verifiedBob())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postJSON(t, secret, "/v1/tenants/bob/rollover", "admin1", ""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("rollover = %d, want 202: %s", rec.Code, rec.Body)
	}
	var got struct {
		ID       UserID   `json:"id"`
		Released []string `json:"released_teams"`
		RunID    string   `json:"run_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body)
	}
	if got.ID != "bob" || !slices.Equal(got.Released, []string{"team-2026"}) || got.RunID != "run-1" {
		t.Errorf("response = %+v, want bob / [team-2026] / run-1", got)
	}

	// Launched AS THE TENANT: the caller sets ROSTERBOT_USER_ID and so the S3
	// prefix the tenant's fresh session cookie lands under.
	if !slices.Equal(jobs.callers, []UserID{"bob"}) {
		t.Fatalf("connect launched as %v, want [bob] — never as the admin", jobs.callers)
	}
	if !slices.Equal(jobs.commands[0], []string{"connect", "--user", "bob"}) {
		t.Errorf("argv = %v", jobs.commands[0])
	}
	// The record was already pending and teamless at launch, so connect takes
	// the DISCOVERY branch and AuthorizeRun stops granting last season's team.
	at := jobs.atLaunch[0]
	if at.Status != ConnPending || at.TeamID != "" {
		t.Errorf("at launch: status %q team %q, want pending and no team", at.Status, at.TeamID)
	}
	if string(conns.conn.CredsCiphertext) != "sealed-creds" {
		t.Error("the stored credentials must survive: connect re-runs on them")
	}
	if _, reason := AuthorizeRun("bob", conns.conn); reason == "" {
		t.Error("a scheduled run was still authorized after the rollover")
	}

	u, _, _ := users.GetUser(context.Background(), "bob")
	if u.TeamID != "" {
		t.Errorf("profile team = %q, want released", u.TeamID)
	}
	if err := users.ClaimTeam(context.Background(), "admin1", "team-2026"); err != nil {
		t.Errorf("last season's claim was not released: %v", err)
	}
}

func TestTenantRollover_RefusesWhileConnectIsInFlight(t *testing.T) {
	pending := verifiedBob()
	pending.Status = ConnPending
	pending.UpdatedAt = time.Now()
	h, secret, users, conns, jobs := rolloverFixture(t, pending)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postJSON(t, secret, "/v1/tenants/bob/rollover", "admin1", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("rollover = %d, want 409: %s", rec.Code, rec.Body)
	}
	if len(jobs.callers) != 0 || conns.puts != 0 {
		t.Errorf("launched %d, wrote %d — an in-flight refusal must change nothing", len(jobs.callers), conns.puts)
	}
	if u, _, _ := users.GetUser(context.Background(), "bob"); u.TeamID != "team-2026" {
		t.Errorf("profile team = %q, want team-2026 untouched", u.TeamID)
	}
}

// A lost version race abstains: no claim released, nothing launched.
func TestTenantRollover_ConnectionConflictChangesNothing(t *testing.T) {
	h, secret, users, conns, jobs := rolloverFixture(t, verifiedBob())
	conns.afterGet = conns.moveUnderneath

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postJSON(t, secret, "/v1/tenants/bob/rollover", "admin1", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("rollover = %d, want 409: %s", rec.Code, rec.Body)
	}
	if len(jobs.callers) != 0 {
		t.Error("connect launched after a lost race")
	}
	if u, _, _ := users.GetUser(context.Background(), "bob"); u.TeamID != "team-2026" {
		t.Errorf("profile team = %q, want team-2026 untouched", u.TeamID)
	}
}

// A tenant who never connected has nothing to re-run: the release alone is
// enough, because their own first connect now discovers the team.
func TestTenantRollover_NeverConnectedReleasesWithoutLaunching(t *testing.T) {
	h, secret, users, _, jobs := rolloverFixture(t, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postJSON(t, secret, "/v1/tenants/bob/rollover", "admin1", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("rollover = %d, want 200: %s", rec.Code, rec.Body)
	}
	if len(jobs.callers) != 0 {
		t.Error("connect launched with no stored credentials")
	}
	if u, _, _ := users.GetUser(context.Background(), "bob"); u.TeamID != "" {
		t.Errorf("profile team = %q, want released", u.TeamID)
	}
}

func TestTenantRollover_LaunchFailureIsReported(t *testing.T) {
	h, secret, _, conns, jobs := rolloverFixture(t, verifiedBob())
	jobs.err = errors.New("ecs down")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postJSON(t, secret, "/v1/tenants/bob/rollover", "admin1", ""))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("rollover = %d, want 502: %s", rec.Code, rec.Body)
	}
	// Pending with no run is the documented recoverable state: a retry after
	// connectInFlightWindow finishes it.
	if conns.conn.Status != ConnPending {
		t.Errorf("status = %q, want pending", conns.conn.Status)
	}
}

func TestTenantRollover_UnknownTenant404s(t *testing.T) {
	h, secret, _, _, _ := rolloverFixture(t, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postJSON(t, secret, "/v1/tenants/nobody/rollover", "admin1", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("rollover = %d, want 404: %s", rec.Code, rec.Body)
	}
}

func TestTenantRollover_MemberForbidden(t *testing.T) {
	h, secret, _, _, jobs := rolloverFixture(t, verifiedBob())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postJSON(t, secret, "/v1/tenants/bob/rollover", "bob", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member rollover = %d, want 403: %s", rec.Code, rec.Body)
	}
	if len(jobs.callers) != 0 {
		t.Error("a member started a rollover")
	}
}
