package lineupapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// memConnectLaunches honours the version, like memConnections: a double that
// accepted every Put would pass with the retry loop deleted.
type memConnectLaunches struct {
	l      ConnectLaunches
	ver    int
	getErr error
	putErr error
	// beforePut runs before each Put is judged, to let another writer land.
	beforePut func()
}

func (m *memConnectLaunches) GetConnectLaunches(context.Context) (ConnectLaunches, error) {
	return m.l, m.getErr
}

func (m *memConnectLaunches) PutConnectLaunches(_ context.Context, l ConnectLaunches) error {
	if m.beforePut != nil {
		m.beforePut()
	}
	if m.putErr != nil {
		return m.putErr
	}
	if l.Version != m.l.Version {
		return ErrConnectLaunchesConflict
	}
	m.set(l.Count, l.WindowStart)
	return nil
}

func (m *memConnectLaunches) set(count int, start int64) {
	m.ver++
	m.l = ConnectLaunches{Count: count, WindowStart: start, Version: IdentityVersion(strconv.Itoa(m.ver))}
}

// The per-account budget starts again for a new account. The ceiling does not:
// here every launch comes from an account with no connection record at all.
func TestConnect_CeilingHoldsAcrossNewAccounts(t *testing.T) {
	launches := &memConnectLaunches{}
	for i := 1; i <= connectLaunchCeiling; i++ {
		h, _, jobs, _ := connectFixtureWith(t, "", launches)
		if rec := submitCreds(t, h); rec.Code != http.StatusAccepted || !jobs.launched {
			t.Fatalf("launch %d = %d, want 202: %s", i, rec.Code, rec.Body)
		}
	}

	h, conns, jobs, sealer := connectFixtureWith(t, "", launches)
	rec := submitCreds(t, h)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("launch over the ceiling = %d, want 429: %s", rec.Code, rec.Body)
	}
	if s, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || s < 1 || s > int(connectLaunchWindow.Seconds()) {
		t.Errorf("Retry-After = %q, want the seconds until the window ends", rec.Header().Get("Retry-After"))
	}
	if jobs.launched || conns.puts != 0 || conns.conn != nil {
		t.Error("a refused check started a Fantrax login or wrote the record")
	}
	_ = sealer

	// A tenant with a proven team is never refused and never counted.
	before := launches.l
	h, _, _, _ = connectFixtureWith(t, "team-7", launches)
	if rec := submitCreds(t, h); rec.Code != http.StatusAccepted {
		t.Fatalf("proven tenant at the ceiling = %d, want 202: %s", rec.Code, rec.Body)
	}
	if launches.l != before {
		t.Errorf("a proven tenant moved the count from %+v to %+v", before, launches.l)
	}

	// The window ends.
	launches.set(connectLaunchCeiling, time.Now().Add(-connectLaunchWindow-time.Minute).Unix())
	h, _, _, _ = connectFixtureWith(t, "", launches)
	if rec := submitCreds(t, h); rec.Code != http.StatusAccepted {
		t.Fatalf("launch in a new window = %d, want 202: %s", rec.Code, rec.Body)
	}
	if launches.l.Count != 1 {
		t.Errorf("new window counts %d, want 1", launches.l.Count)
	}
}

// Another account takes the last launch between the check and the count. The
// record is already written as pending, so it must go back.
func TestConnect_CeilingReachedDuringTheRequestRestoresTheRecord(t *testing.T) {
	launches := &memConnectLaunches{}
	start := time.Now().Unix()
	launches.set(connectLaunchCeiling-1, start)
	raced := false
	launches.beforePut = func() {
		if !raced {
			raced = true
			launches.set(connectLaunchCeiling, start)
		}
	}
	h, conns, jobs, _ := connectFixtureWith(t, "", launches)
	conns.conn = ambiguousConn()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, asAlice(t, http.MethodPost, `{"team_id":"12"}`))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429: %s", rec.Code, rec.Body)
	}
	if !raced {
		t.Fatal("the race never happened")
	}
	if jobs.launched || launches.l.Count != connectLaunchCeiling {
		t.Errorf("launched=%v count=%d, want no launch and %d", jobs.launched, launches.l.Count, connectLaunchCeiling)
	}
	if !awaitingTeamChoice(conns.conn) || len(conns.conn.OwnedTeams) != 2 {
		t.Errorf("record = %+v, want the team choice back", conns.conn)
	}
}

func TestConnect_ALostCountRaceIsCountedAgain(t *testing.T) {
	launches := &memConnectLaunches{}
	launches.set(3, time.Now().Unix())
	raced := false
	launches.beforePut = func() {
		if !raced {
			raced = true
			launches.set(4, launches.l.WindowStart)
		}
	}
	h, _, _, _ := connectFixtureWith(t, "", launches)
	if rec := submitCreds(t, h); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202: %s", rec.Code, rec.Body)
	}
	if launches.l.Count != 5 {
		t.Fatalf("count = %d, want 5: both launches must count", launches.l.Count)
	}
}

// A count that cannot be read or written proves nothing about the ceiling, so
// no login may start.
func TestConnect_CeilingFailsClosed(t *testing.T) {
	boom := errors.New("simulated store failure")
	for name, tc := range map[string]struct {
		store ConnectLaunchStore
		want  int
	}{
		"not wired":    {nil, http.StatusNotImplemented},
		"read fails":   {&memConnectLaunches{getErr: boom}, http.StatusBadGateway},
		"write fails":  {&memConnectLaunches{putErr: boom}, http.StatusBadGateway},
		"always moves": {&memConnectLaunches{putErr: ErrConnectLaunchesConflict}, http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			h, conns, jobs, _ := connectFixtureWith(t, "", tc.store)
			if rec := submitCreds(t, h); rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if jobs.launched {
				t.Error("a Fantrax login started without a count")
			}
			if conns.conn != nil && conns.conn.Status == ConnPending {
				t.Error("the record says a check is running")
			}
		})
	}
}

// --- a launch that fails (rosterbot-1h81 item 2) --------------------------------

// The sealed credentials are still good and Fantrax already named the teams.
// Without them the user must type the Fantrax password again.
func TestConnect_AFailedLaunchKeepsTheTeamChoice(t *testing.T) {
	h, conns, jobs, _ := connectFixture(t, "")
	conns.conn = ambiguousConn()
	jobs.err = errors.New("ECS is unavailable")

	choose := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, asAlice(t, http.MethodPost, `{"team_id":"12"}`))
		return rec
	}
	if rec := choose(); rec.Code != http.StatusBadGateway {
		t.Fatalf("failed launch = %d, want 502: %s", rec.Code, rec.Body)
	}
	if teams, _ := connectStatusBody(t, h)["owned_teams"].([]any); len(teams) != 2 {
		t.Fatalf("owned_teams after a failed launch = %v, want both teams", teams)
	}
	// An error does not prove that no task started, so the attempt counts.
	if conns.conn.ConnectAttempts != 1 {
		t.Errorf("attempts = %d, want 1", conns.conn.ConnectAttempts)
	}

	jobs.err = nil
	if rec := choose(); rec.Code != http.StatusAccepted {
		t.Fatalf("the same choice again = %d, want 202: %s", rec.Code, rec.Body)
	}
	if conns.conn.TeamID != "12" || string(conns.conn.CredsCiphertext) != "sealed:creds-fantrax-accepted" {
		t.Errorf("record = team %q creds %q", conns.conn.TeamID, conns.conn.CredsCiphertext)
	}
}

// The credentials path has the same stuck record. What goes back depends on
// what was there.
func TestConnect_AFailedLaunchNeverLeavesAPendingRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		before *FantraxConnection
		want   ConnStatus
	}{
		"no record before":       {nil, ConnCheckFailed},
		"verified before":        {&FantraxConnection{UserID: "alice", Status: ConnVerified, TeamID: "team-7", CredsCiphertext: []byte("old")}, ConnVerified},
		"abandoned check before": {&FantraxConnection{UserID: "alice", Status: ConnPending, CredsCiphertext: []byte("old")}, ConnCheckFailed},
	} {
		t.Run(name, func(t *testing.T) {
			h, conns, jobs, _ := connectFixture(t, "team-7")
			conns.conn = tc.before
			jobs.err = errors.New("ECS is unavailable")
			if rec := submitCreds(t, h); rec.Code != http.StatusBadGateway {
				t.Fatalf("status %d, want 502: %s", rec.Code, rec.Body)
			}
			if conns.conn.Status != tc.want {
				t.Fatalf("record = %q, want %q", conns.conn.Status, tc.want)
			}
			if tc.want == ConnVerified && string(conns.conn.CredsCiphertext) != "old" {
				t.Error("a verified record came back with credentials nobody checked")
			}
		})
	}
}

// The task can start although the launch call reports an error. Its result is
// newer than the record we want to put back.
func TestConnect_AFailedLaunchDoesNotOverwriteAResult(t *testing.T) {
	conns := &memConnections{conn: ambiguousConn()}
	jobs := &startsAnywayJobs{conns: conns}
	users := NewFileUserStore(t.TempDir())
	if err := users.CreateUser(t.Context(), &User{ID: "alice", Email: "a@example.test", Role: RoleMember, Status: UserActive}); err != nil {
		t.Fatal(err)
	}
	h := Handler(Config{Token: testToken, SessionSecret: testSecret, Users: users, Connections: conns,
		ConnectLaunches: &memConnectLaunches{}, Sealer: &recordingSealer{}, Jobs: jobs})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, asAlice(t, http.MethodPost, `{"team_id":"12"}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502: %s", rec.Code, rec.Body)
	}
	if conns.conn.Status != ConnVerified {
		t.Fatalf("record = %q, want the verified result of the task", conns.conn.Status)
	}
}

type startsAnywayJobs struct{ conns *memConnections }

func (j *startsAnywayJobs) Run(context.Context, UserID, []string) (string, error) {
	j.conns.moveUnderneath()
	j.conns.conn.Status = ConnVerified
	return "", errors.New("response lost")
}
