package lineupapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"
)

// The connect ceiling: how many checks ALL accounts with no proven team may
// start together in one window (rosterbot-1h81).
//
// connectBudget limits one account, and its count is on the connection record.
// An account that deletes itself and signs up again gets a new record and a new
// budget. This count belongs to the deployment, so a new account does not reset
// it. It uses the same rule as the budget for who counts: a tenant with a
// proven team is never counted and never refused.
//
// Jon chose 25 on 2026-12-15: five new accounts can each use their full budget
// in one window. The cost is that somebody who spends all 25 blocks the first
// connect of every other new user until the window ends.
//
// The window is fixed, not sliding: it opens with the first launch. Two windows
// can therefore touch, and at most 2x the ceiling can start in a short time.
const (
	connectLaunchCeiling = 25
	connectLaunchWindow  = connectBudgetWindow
)

// ConnectLaunches is the deployment-wide count. The zero value means that
// nothing was counted yet.
type ConnectLaunches struct {
	Count int
	// WindowStart is Unix seconds, for the reason
	// FantraxConnection.ConnectWindowStart is.
	WindowStart int64

	// Version is the optimistic-concurrency token, with the rules of
	// Identity.Version: empty asserts that no record exists.
	Version IdentityVersion `json:"-"`
}

// ErrConnectLaunchesConflict reports that the count moved between a read and
// the write that was based on it.
var ErrConnectLaunchesConflict = errors.New("lineupapi: connect launch count changed concurrently")

// ConnectLaunchStore keeps the count. Put is conditional on l.Version and fails
// with ErrConnectLaunchesConflict. A blind write would lose launches exactly
// when many arrive together, which is the case the ceiling is for.
type ConnectLaunchStore interface {
	GetConnectLaunches(ctx context.Context) (ConnectLaunches, error)
	PutConnectLaunches(ctx context.Context, l ConnectLaunches) error
}

// current returns the count as of now. An expired window reads as a new one
// that opens now, under the same version.
func (l ConnectLaunches) current(now time.Time) ConnectLaunches {
	if l.WindowStart == 0 || now.Sub(time.Unix(l.WindowStart, 0)) >= connectLaunchWindow {
		l.Count, l.WindowStart = 0, now.Unix()
	}
	return l
}

// connectCeilingRefusal answers the request if an account with no proven team
// may not start a check now, and reports whether it did. It only reads. Its
// job is to refuse before the connection record is touched, so that a full
// window costs a caller nothing. countConnectLaunch is what enforces.
func (cfg Config) connectCeilingRefusal(w http.ResponseWriter, r *http.Request, now time.Time) bool {
	if cfg.ConnectLaunches == nil {
		writeErr(w, http.StatusNotImplemented, "connect is not configured")
		return true
	}
	l, err := cfg.ConnectLaunches.GetConnectLaunches(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "connection store unavailable")
		return true
	}
	if l = l.current(now); l.Count >= connectLaunchCeiling {
		writeConnectCeiling(w, l, now)
		return true
	}
	return false
}

// countConnectLaunch counts one launch, or answers the request and reports
// false if it may not start.
//
// The caller runs it AFTER it wrote the pending record, never before. That
// write is conditional, so one account passes it once per check. If the count
// came first, one account could send many requests at the same time and spend
// the whole ceiling on one check.
//
// A launch that then fails stays counted. An error from the launcher does not
// prove that no task started.
func (cfg Config) countConnectLaunch(w http.ResponseWriter, r *http.Request, now time.Time) bool {
	err := ErrConnectLaunchesConflict
	for attempt := 0; attempt < connectPutAttempts && errors.Is(err, ErrConnectLaunchesConflict); attempt++ {
		var l ConnectLaunches
		if l, err = cfg.ConnectLaunches.GetConnectLaunches(r.Context()); err != nil {
			break
		}
		if l = l.current(now); l.Count >= connectLaunchCeiling {
			writeConnectCeiling(w, l, now)
			return false
		}
		l.Count++
		err = cfg.ConnectLaunches.PutConnectLaunches(r.Context(), l)
	}
	if err != nil {
		log.Printf("lineupapi: connect refused, the launch could not be counted: %v", err)
		writeErr(w, http.StatusBadGateway, "could not start verification")
		return false
	}
	return true
}

func writeConnectCeiling(w http.ResponseWriter, l ConnectLaunches, now time.Time) {
	// This line is the only signal that the ceiling is reached.
	log.Printf("lineupapi: connect refused, %d launches by accounts with no proven team at ceiling %d",
		l.Count, connectLaunchCeiling)
	retry := time.Unix(l.WindowStart, 0).Add(connectLaunchWindow).Sub(now)
	w.Header().Set("Retry-After", strconv.Itoa(max(int(retry.Seconds()), 1)))
	writeErr(w, http.StatusTooManyRequests, "connect is busy; try again later")
}

// undoPendingConnection takes back the pending record of a check that did not
// start. written is the record as this request wrote it, and prev is the one it
// replaced (nil if there was none).
//
// Without this the record says "checking" for connectInFlightWindow with no
// check running. On a team choice the replaced record also holds the teams that
// the choice is made from, and nothing else does: the user had to type the
// Fantrax password again.
//
// prev goes back whole, with its own credentials, so a verified tenant stays
// verified. If there is no prev, or prev is itself a check that never reported,
// the record becomes check_failed, which tells the user to try again.
//
// The attempt stays in the account's budget, for the reason that
// countConnectLaunch gives. The write is conditional on the record being
// untouched. If it lost, a task did start and its result is the newer one.
func (cfg Config) undoPendingConnection(ctx context.Context, written, prev *FantraxConnection) {
	next := *written
	if prev != nil && prev.Status != ConnPending {
		next = *prev
	} else {
		next.Status, next.LastError = ConnCheckFailed, ConnErrCheckFailed
	}
	next.Version = written.Version
	next.ConnectAttempts, next.ConnectWindowStart = written.ConnectAttempts, written.ConnectWindowStart

	// A caller that went away can be the reason the launch failed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := cfg.Connections.PutConnection(ctx, &next); err != nil {
		log.Printf("lineupapi: could not take back the pending connection of user %q: %v", written.UserID, err)
	}
}
