package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/opsalert"
	"github.com/nixon-commits/rosterbot/internal/s3blob/s3blobtest"
)

// NOTE: this file must NOT import internal/lineupapi, even in a test. `go mod
// tidy` in this module resolves the test imports of the module's own packages,
// so a test-only import of lineupapi would pull fantrax and chromedp into
// opsnotify/go.sum — the exact weight opsalert.Record exists to avoid. The
// fidelity of Record against the real ledger type is guarded instead by
// internal/opsalert/contract_test.go, which lives in the root module where that
// dependency is free.

// ecsDetail builds an ECS Task State Change detail body.
func ecsDetail(taskID, lastStatus, stoppedReason string, exitCode *int, command []string) json.RawMessage {
	container := map[string]any{"name": "bot", "lastStatus": lastStatus}
	if exitCode != nil {
		container["exitCode"] = *exitCode
	}
	d := map[string]any{
		"clusterArn":    "arn:aws:ecs:us-west-1:476646938644:cluster/InfraStack-Cluster",
		"taskArn":       "arn:aws:ecs:us-west-1:476646938644:task/InfraStack-Cluster/" + taskID,
		"lastStatus":    lastStatus,
		"stoppedReason": stoppedReason,
		"containers":    []any{container},
		"overrides": map[string]any{
			"containerOverrides": []any{map[string]any{"name": "bot", "command": command}},
		},
	}
	b, err := json.Marshal(d)
	if err != nil {
		panic(err)
	}
	return b
}

// fakeLedger installs a ledgerReader backed by an in-memory S3, seeded with the
// given records newest-first, and restores the previous reader afterwards.
func fakeLedger(t *testing.T, recs []opsalert.Record) {
	t.Helper()
	objects := map[string][]byte{}
	for i, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		// Ledger keys sort newest-first ascending, so an increasing index
		// reproduces the real inverted-timestamp ordering.
		objects[fmt.Sprintf("runledger/%010d-%s.json", i, r.ID)] = b
	}
	fake := s3blobtest.With(objects)
	prev := ledger
	ledger = &ledgerReader{blob: fake.Blob("state", "runledger/")}
	t.Cleanup(func() { ledger = prev })
}

func run(id, command, status string, exit int) opsalert.Record {
	r := opsalert.Record{ID: id, Command: command, Status: status}
	if status != opsalert.StatusRunning {
		e := exit
		r.ExitCode = &e
	}
	if status == opsalert.StatusFailed {
		r.LogTail = "fantrax API error STALE_CLIENT: outdated cached version"
	}
	return r
}

const optimizeCmd = "optimize --matchup --archive-projections"

func TestHandleTask_FirstFailureAlerts(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)

	one := 1
	detail := ecsDetail("task1", "STOPPED", "Essential container in task exited", &one,
		strings.Fields(optimizeCmd))
	if err := handleTask(context.Background(), detail); err != nil {
		t.Fatal(err)
	}

	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1: %v", len(*got), *got)
	}
	msg := (*got)[0]
	for _, want := range []string{"optimize failed", "exit 1", "STALE_CLIENT"} {
		if !strings.Contains(msg, want) {
			t.Errorf("send %q missing %q", msg, want)
		}
	}
}

func TestHandleTask_SecondFailureIsSilent(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("task2", optimizeCmd, opsalert.StatusFailed, 1),
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)

	one := 1
	if err := handleTask(context.Background(),
		ecsDetail("task2", "STOPPED", "", &one, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 0 {
		t.Errorf("got %d sends, want 0: %v", len(*got), *got)
	}
}

func TestHandleTask_SuccessAfterFailuresRecovers(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("task3", optimizeCmd, opsalert.StatusSuccess, 0),
		run("task2", optimizeCmd, opsalert.StatusFailed, 1),
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)

	zero := 0
	if err := handleTask(context.Background(),
		ecsDetail("task3", "STOPPED", "", &zero, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1: %v", len(*got), *got)
	}
	if !strings.Contains((*got)[0], "recovered after 2 failures") {
		t.Errorf("send = %q", (*got)[0])
	}
}

// This is what production actually looks like for an OOM kill:
// entrypoint.sh's start-of-run write left a RUNNING record behind at the same
// ledger key the terminal write would have overwritten, and the container
// died before it could ever make that terminal write. No streak is
// computable — the ledger's most recent word on this run is "still running",
// which is not a status this run will ever update — so it always alerts.
//
// This fixture used to omit the RUNNING record entirely, which only matches
// an image-pull failure (see TestHandleTask_ImagePullFailureAlertsUnconditionally
// below) — the entrypoint never runs in that case, so there is truly no
// record of any kind. A stopped task whose RUNNING record survives is the
// far more common crash shape, and the one the ledger-lookup guard must
// still catch.
func TestHandleTask_OOMWithSurvivingRunningRecordAlerts(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("ghost", optimizeCmd, opsalert.StatusRunning, 0),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)

	// OOM kills leave no exit code at all — the container is killed out from
	// under the process, not given the chance to exit.
	detail := ecsDetail("ghost", "STOPPED", "OutOfMemoryError: Container killed", nil,
		strings.Fields(optimizeCmd))
	if err := handleTask(context.Background(), detail); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1: %v", len(*got), *got)
	}
	for _, want := range []string{"died", "OutOfMemoryError", "ghost"} {
		if !strings.Contains((*got)[0], want) {
			t.Errorf("send %q missing %q", (*got)[0], want)
		}
	}
}

// SIGKILL to pid 1 is the other common crash shape sharing the same signature
// as the OOM case: a surviving RUNNING record, but this time with a non-zero
// exit code rather than none at all.
func TestHandleTask_SIGKILLWithSurvivingRunningRecordAlerts(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("victim", optimizeCmd, opsalert.StatusRunning, 0),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)

	oneThirtySeven := 137
	detail := ecsDetail("victim", "STOPPED", "Essential container in task exited", &oneThirtySeven,
		strings.Fields(optimizeCmd))
	if err := handleTask(context.Background(), detail); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1: %v", len(*got), *got)
	}
	for _, want := range []string{"died", "victim"} {
		if !strings.Contains((*got)[0], want) {
			t.Errorf("send %q missing %q", (*got)[0], want)
		}
	}
}

// An image-pull failure never runs the entrypoint at all, so it is the one
// crash shape that genuinely leaves no ledger record of any kind — not even
// a RUNNING one. This must keep alerting unconditionally too.
func TestHandleTask_ImagePullFailureAlertsUnconditionally(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)

	detail := ecsDetail("imgpull", "STOPPED", "CannotPullContainerError: pull access denied", nil,
		strings.Fields(optimizeCmd))
	if err := handleTask(context.Background(), detail); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1: %v", len(*got), *got)
	}
	for _, want := range []string{"died", "CannotPullContainerError", "imgpull"} {
		if !strings.Contains((*got)[0], want) {
			t.Errorf("send %q missing %q", (*got)[0], want)
		}
	}
}

// entrypoint.sh's terminal run-ledger write is best-effort (`|| true`), so a
// run that actually succeeded can also end with only its RUNNING record
// surviving — the same ledger shape as a crash, but with exit code 0. Before
// the fix this fell through to Streak against whatever history preceded it,
// which here includes a prior FAILED run for the same command: Streak would
// read that as the newest terminal record and open a false "failed" streak
// on a run that in fact succeeded. There is nothing true to say about this
// run's outcome — the ledger simply doesn't describe it — so the right
// answer is silence, not a guess in either direction.
func TestHandleTask_LostTerminalWriteOnSuccessIsSilent(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("task2", optimizeCmd, opsalert.StatusRunning, 0),
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)

	zero := 0
	detail := ecsDetail("task2", "STOPPED", "", &zero, strings.Fields(optimizeCmd))
	if err := handleTask(context.Background(), detail); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 0 {
		t.Fatalf("got %d sends, want 0 (no false failed alert): %v", len(*got), *got)
	}
}

// The STATE_BUCKET-unset path: every other test in this file installs a fake
// ledger before calling handleTask, so this is the only coverage of what
// actually happens when main never wired one up. It must stay a quiet no-op,
// not a hard failure — CDK always sets STATE_BUCKET in production, and a hard
// init failure here would take CodeBuild build notifications down with it,
// since both event sources share this one Lambda.
func TestHandleTask_NilLedgerNoPanic(t *testing.T) {
	prev := ledger
	ledger = nil
	t.Cleanup(func() { ledger = prev })
	got := capture(t)

	one := 1
	detail := ecsDetail("task1", "STOPPED", "", &one, strings.Fields(optimizeCmd))
	if err := handleTask(context.Background(), detail); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 0 {
		t.Errorf("got %d sends, want 0: %v", len(*got), *got)
	}
}

// Non-terminal transitions arrive on the same rule; only STOPPED is actionable.
func TestHandleTask_IgnoresNonStoppedStates(t *testing.T) {
	fakeLedger(t, nil)
	got := capture(t)
	if err := handleTask(context.Background(),
		ecsDetail("task1", "RUNNING", "", nil, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 0 {
		t.Errorf("got %d sends, want 0", len(*got))
	}
}

// A task with no container command override is not one of ours.
func TestHandleTask_IgnoresTasksWithNoCommand(t *testing.T) {
	fakeLedger(t, nil)
	got := capture(t)
	one := 1
	if err := handleTask(context.Background(),
		ecsDetail("task1", "STOPPED", "", &one, nil)); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 0 {
		t.Errorf("got %d sends, want 0", len(*got))
	}
}

func TestEcsTaskDetail_Failed(t *testing.T) {
	zero, one := 0, 1
	tests := []struct {
		name string
		exit *int
		want bool
	}{
		{"clean exit is not a failure", &zero, false},
		{"non-zero exit is a failure", &one, true},
		{"absent exit code means the container never ran", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var d ecsTaskDetail
			if err := json.Unmarshal(ecsDetail("t", "STOPPED", "", tt.exit, []string{"grade"}), &d); err != nil {
				t.Fatal(err)
			}
			if got := d.failed(); got != tt.want {
				t.Errorf("failed() = %v, want %v", got, tt.want)
			}
		})
	}
}

// A task that never placed has no containers at all — treat that as a failure
// rather than silently reading it as "everything exited zero".
func TestEcsTaskDetail_NoContainersIsAFailure(t *testing.T) {
	var d ecsTaskDetail
	if err := json.Unmarshal([]byte(`{"lastStatus":"STOPPED","containers":[]}`), &d); err != nil {
		t.Fatal(err)
	}
	if !d.failed() {
		t.Error("failed() = false for a task with no containers, want true")
	}
}

func TestEcsTaskDetail_TaskIDAndCommand(t *testing.T) {
	var d ecsTaskDetail
	one := 1
	if err := json.Unmarshal(ecsDetail("abc123", "STOPPED", "", &one, strings.Fields(optimizeCmd)), &d); err != nil {
		t.Fatal(err)
	}
	if got := d.taskID(); got != "abc123" {
		t.Errorf("taskID() = %q, want %q", got, "abc123")
	}
	if got := d.command(); got != optimizeCmd {
		t.Errorf("command() = %q, want %q", got, optimizeCmd)
	}
}

func TestLedgerReader_ReadsNewestFirst(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("newest", optimizeCmd, opsalert.StatusFailed, 1),
		run("middle", optimizeCmd, opsalert.StatusSuccess, 0),
		run("oldest", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	// These records carry no started_at at all, which is the second thing
	// this asserts: a record the cutoff cannot be applied to is kept, because
	// Streak counts a streak by ordering and would otherwise lose a run to a
	// malformed timestamp.
	recs, err := ledger.since(context.Background(), hbNow.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("got %d records, want 3", len(recs))
	}
	if recs[0].ID != "newest" {
		t.Errorf("recs[0].ID = %q, want %q", recs[0].ID, "newest")
	}
	if recs[0].LogTail == "" {
		t.Error("log tail was dropped in decoding")
	}
}

// The read is bounded by the cutoff and by nothing else: how many records lie
// inside it is whatever the ledger's traffic puts there. This is the property
// the count window did not have, and the reason one command's history could be
// truncated by another command's volume.
func TestLedgerReader_StopsAtTheCutoffNotAtACount(t *testing.T) {
	var recs []opsalert.Record
	for i := 0; i < 40; i++ {
		recs = append(recs, ranAt(fmt.Sprintf("t%02d", i), optimizeCmd,
			time.Duration(i)*time.Hour, opsalert.StatusSuccess))
	}
	fakeLedger(t, recs)

	// More than fetchConcurrency records in all, so the cutoff is reached
	// part-way through the chunked walk rather than inside the first chunk.
	got, err := ledger.since(context.Background(), hbNow.Add(-36*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// 37, not 36: the cutoff is inclusive — "started at or after" — so the
	// record sitting exactly on it is inside the window.
	if len(got) != 37 {
		t.Fatalf("got %d records, want the 37 at or after the cutoff", len(got))
	}
	if got[len(got)-1].ID != "t36" {
		t.Errorf("oldest kept = %q, want t36 — the record exactly on the cutoff is kept",
			got[len(got)-1].ID)
	}
}

// --- Duplicate delivery (rosterbot-chs) ---

// EventBridge can deliver one event more than once, and async-invoke retries on
// a returned error. The verdict is a pure function of the ledger and the ledger
// does not move between deliveries, so without a marker the second delivery
// recomputes the identical alert and pushes it again.
func TestHandleTask_DuplicateDeliveryAlertsOnce(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)
	fakeMarkers(t)

	one := 1
	detail := ecsDetail("task1", "STOPPED", "", &one, strings.Fields(optimizeCmd))
	for i := 0; i < 3; i++ {
		if err := handleTask(context.Background(), detail); err != nil {
			t.Fatalf("delivery %d: %v", i, err)
		}
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends across 3 deliveries, want 1: %v", len(*got), *got)
	}
}

// The crash path (no terminal ledger record) has no streak to deduplicate it and
// always sends, so it needs the marker just as much.
func TestHandleTask_DuplicateDeliveryOfACrashAlertsOnce(t *testing.T) {
	fakeLedger(t, []opsalert.Record{
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	got := capture(t)
	fakeMarkers(t)

	detail := ecsDetail("task9", "STOPPED", "OutOfMemoryError: Container killed due to memory usage",
		nil, strings.Fields(optimizeCmd))
	for i := 0; i < 2; i++ {
		if err := handleTask(context.Background(), detail); err != nil {
			t.Fatalf("delivery %d: %v", i, err)
		}
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends across 2 deliveries, want 1: %v", len(*got), *got)
	}
	if !strings.Contains((*got)[0], "died") {
		t.Errorf("send = %q, want the crash alert", (*got)[0])
	}
}

// Deduplication is per task, so a genuinely different failed run still alerts —
// the marker must not become a mute on the command.
func TestHandleTask_ADifferentTaskStillAlerts(t *testing.T) {
	got := capture(t)
	fakeMarkers(t)
	one := 1

	fakeLedger(t, []opsalert.Record{
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	if err := handleTask(context.Background(),
		ecsDetail("task1", "STOPPED", "", &one, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}

	// A later, unrelated outage on the same command: one success in between
	// closes the first streak, so this is a fresh "Started".
	fakeLedger(t, []opsalert.Record{
		run("task3", optimizeCmd, opsalert.StatusFailed, 1),
		run("task2", optimizeCmd, opsalert.StatusSuccess, 0),
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
	})
	if err := handleTask(context.Background(),
		ecsDetail("task3", "STOPPED", "", &one, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}

	if len(*got) != 2 {
		t.Fatalf("got %d sends, want 2 (one per outage): %v", len(*got), *got)
	}
}

// runU is run for one tenant: the same command string, a different tenant.
func runU(id, command, user, status string, exit int) opsalert.Record {
	r := run(id, command, status, exit)
	r.UserID = user
	return r
}

// The whole point of the (command, user_id) key, driven end to end through the
// Lambda. Three tenants run the same command string into one ledger; bob fails
// every round while alice and carol succeed. Keyed on the command alone, bob's
// streak is broken by his neighbours' successes on every single round and the
// third failure — the one that should escalate — grades as a first failure at
// most, usually as nothing at all.
//
// The tenant is taken from bob's own terminal ledger record rather than from the
// ECS event: the record is already fetched here, and the event shape carries no
// tenant of its own.
func TestHandleTask_TenantsDoNotContaminateEachOther(t *testing.T) {
	var recs []opsalert.Record
	prepend := func(r opsalert.Record) { recs = append([]opsalert.Record{r}, recs...) }
	for i := 0; i < 3; i++ {
		prepend(runU(fmt.Sprintf("a%d", i), optimizeCmd, "alice", opsalert.StatusSuccess, 0))
		prepend(runU(fmt.Sprintf("b%d", i), optimizeCmd, "bob", opsalert.StatusFailed, 1))
		prepend(runU(fmt.Sprintf("c%d", i), optimizeCmd, "carol", opsalert.StatusSuccess, 0))
	}
	fakeLedger(t, recs)
	got := capture(t)
	fakeMarkers(t)

	one := 1
	if err := handleTask(context.Background(),
		ecsDetail("b2", "STOPPED", "", &one, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1: %v", len(*got), *got)
	}
	for _, want := range []string{"still failing", "3", "bob"} {
		if !strings.Contains((*got)[0], want) {
			t.Errorf("send %q missing %q", (*got)[0], want)
		}
	}

	// And a healthy tenant's stopped task stays quiet, rather than inheriting
	// bob's failures as its own streak.
	zero := 0
	if err := handleTask(context.Background(),
		ecsDetail("a2", "STOPPED", "", &zero, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends, want still 1: %v", len(*got), *got)
	}
}

// Two tenants' tasks are two distinct ECS tasks, so the task-scoped dedup key is
// already per-tenant — but only as long as it stays derived from the task id.
// Pinned here because the property is load-bearing and invisible: nothing else
// in this package mentions a tenant.
func TestEcsTaskDetail_DedupeKeyIsPerTaskAndThereforePerTenant(t *testing.T) {
	var a, b ecsTaskDetail
	if err := json.Unmarshal(ecsDetail("taskA", "STOPPED", "", nil, strings.Fields(optimizeCmd)), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(ecsDetail("taskB", "STOPPED", "", nil, strings.Fields(optimizeCmd)), &b); err != nil {
		t.Fatal(err)
	}
	if a.dedupeKey() == b.dedupeKey() {
		t.Errorf("two tenants' tasks share dedupe key %q", a.dedupeKey())
	}
}

// A silent verdict must not claim the task's marker: if the same task is later
// re-delivered in a state that does warrant an alert, the marker left by the
// quiet pass would suppress it.
func TestHandleTask_SilentVerdictLeavesTheMarkerUnclaimed(t *testing.T) {
	got := capture(t)
	fake := fakeMarkers(t)

	fakeLedger(t, []opsalert.Record{
		run("task2", optimizeCmd, opsalert.StatusFailed, 1),
		run("task1", optimizeCmd, opsalert.StatusFailed, 1),
		run("task0", optimizeCmd, opsalert.StatusSuccess, 0),
	})
	one := 1
	if err := handleTask(context.Background(),
		ecsDetail("task2", "STOPPED", "", &one, strings.Fields(optimizeCmd))); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 0 {
		t.Fatalf("got %d sends, want 0", len(*got))
	}
	if len(fake.Keys()) != 0 {
		t.Errorf("wrote markers %v for a silent verdict", fake.Keys())
	}
}

// timedRun is run with a start timestamp on it. The clock is what paces
// re-escalation, and it is what every real ledger record carries — a record's
// storage key is derived from its started_at.
func timedRun(id, command, status string, exit int, at time.Time) opsalert.Record {
	r := run(id, command, status, exit)
	r.StartedAt = at.Format(time.RFC3339)
	return r
}

// TestHandleTask_LongOutageKeepsReachingThePushChannel is the end-to-end half
// of the re-escalation change. Streak returning Escalated a second time is only
// worth anything if the Lambda actually sends it, and that turns on the task
// path's marker being keyed on the stopped task's own id: one marker per run,
// so each re-escalation carries its own at-most-once identity instead of being
// suppressed by the first escalation's marker.
//
// The replay is the 2026-12-01 outage on the hourly job: 45 failing runs over
// 44 hours, every one of them a STALE_CLIENT exit. Under the old contract this
// produced two pushes in the first two hours and then nothing for the
// remaining 42.
func TestHandleTask_LongOutageKeepsReachingThePushChannel(t *testing.T) {
	const hours = 44
	start := time.Date(2026, 12, 1, 21, 0, 54, 0, time.UTC)
	one := 1

	// The replay's instants are absolute and handleTask derives the streak
	// horizon from now(), so an unfrozen clock makes this test decay rather
	// than fail: it passed when it was written and started failing exactly
	// seven days later, once StreakHorizon's floor had marched past the head
	// of the replay. The early runs' own terminal records then fell outside
	// the window, terminalRecord stopped finding them, and their verdicts came
	// out as "no ledger record" crash alerts instead of streak pushes — a
	// green suite that goes red on a calendar rather than on a commit. Pin the
	// clock to the end of the replay, where an operator would be reading it.
	freezeClock(t, start.Add(hours*time.Hour))

	got := capture(t)

	// Newest first, as the real ledger lists. One healthy run before the
	// outage, so the first failure reads as a start rather than as history.
	recs := []opsalert.Record{
		timedRun("task00", optimizeCmd, opsalert.StatusSuccess, 0, start.Add(-time.Hour)),
	}

	var late int
	for h := 0; h <= hours; h++ {
		at := start.Add(time.Duration(h) * time.Hour)
		id := fmt.Sprintf("task%02d", h+1)
		recs = append([]opsalert.Record{
			timedRun(id, optimizeCmd, opsalert.StatusFailed, 1, at),
		}, recs...)
		fakeLedger(t, recs)

		before := len(*got)
		detail := ecsDetail(id, "STOPPED", "Essential container in task exited", &one,
			strings.Fields(optimizeCmd))
		if err := handleTask(context.Background(), detail); err != nil {
			t.Fatal(err)
		}
		if len(*got) > before && h >= 18 {
			late++
		}
	}

	if len(*got) <= 2 {
		t.Fatalf("got %d pushes over %dh, want more than 2: %v", len(*got), hours, *got)
	}
	// Hour 18 is where the real alert channel went quiet and stayed quiet.
	if late == 0 {
		t.Fatalf("no push after hour 18 of a %dh outage \u2014 the measured defect: %v", hours, *got)
	}
	// Every push must still be triageable from a lock screen, and the repeats
	// must say how long it has been going rather than repeating one sentence.
	var withSpan int
	for _, m := range *got {
		if !strings.Contains(m, "STALE_CLIENT") {
			t.Errorf("push %q lost the cause", m)
		}
		if strings.Contains(m, "still failing") && strings.Contains(m, " over ") {
			withSpan++
		}
	}
	if withSpan == 0 {
		t.Errorf("no escalation reported the outage's length: %v", *got)
	}
}

// --- The ledger read's bound (the 2026-12-07 audit) ---

// failedAt is ranAt with the exit code and log tail a real FAILED record
// carries, so what this drives through handleTask renders the message
// production would have sent.
func failedAt(id, command string, ago time.Duration) opsalert.Record {
	r := ranAt(id, command, ago, opsalert.StatusFailed)
	one := 1
	r.ExitCode = &one
	r.LogTail = "fantrax API error STALE_CLIENT: outdated cached version"
	return r
}

// TestHandleTask_DailyStreakSurvivesABusyLedger is the measured defect, driven
// end to end through the Lambda.
//
// The streak read used to take the newest 200 ledger records. 200 was chosen at
// "~26 runs/day across all jobs ... roughly a week of history"; the audit
// measured 68.2 runs/day, so 200 records was under three days, and a daily
// command's six-failure outage reached the grader as three failures — which is
// exactly opsalert.EscalateAt, so the verdict that should have said "down for
// five days" said "3× in a row" and re-armed its escalation off the truncation
// rather than off the outage.
//
// Both halves are asserted against the same seeded ledger. The first half
// re-reads it at the old bound and insists the truncation is really there, so
// this cannot quietly pass for the wrong reason if the fixture ever stops
// reproducing the measurement; the second half asserts the streak the Lambda
// now grades from that identical history.
func TestHandleTask_DailyStreakSurvivesABusyLedger(t *testing.T) {
	const (
		daily  = "grade"
		filler = "optimize --archive-projections"
		// The measured fleet rate, and the window it made of 200 records.
		fleetPerDay = 68
		oldWindow   = 200
		days        = 7
	)
	freezeClock(t, hbNow)
	// The live cadence table's three shapes. The weekly entry is what sets the
	// horizon — see opsalert.StreakHorizon — so this exercises the production
	// bound rather than the no-table floor.
	withSchedules(t, []opsalert.Schedule{
		{Command: filler, MaxGapSeconds: 13 * 3600},
		{Command: daily, MaxGapSeconds: 26 * 3600},
		{Command: "recap-site --out dist", MaxGapSeconds: 8 * 24 * 3600},
	})

	// Six consecutive daily failures, newest first, and the success that opened
	// the outage one day behind the last of them. Five minutes past the hour so
	// a daily record never ties with a filler record on its timestamp.
	const skew = 5 * time.Minute
	var recs []opsalert.Record
	for i := 0; i < 6; i++ {
		recs = append(recs, failedAt(fmt.Sprintf("grade-d%d", i), daily,
			time.Duration(i)*24*time.Hour+skew))
	}
	recs = append(recs, ranAt("grade-d6", daily, 6*24*time.Hour+skew, opsalert.StatusSuccess))

	// The rest of the fleet, healthy, at the rate that did the truncating.
	for i := 0; i < days*fleetPerDay; i++ {
		recs = append(recs, ranAt(fmt.Sprintf("fleet-%04d", i), filler,
			time.Duration(i)*(24*time.Hour/fleetPerDay), opsalert.StatusSuccess))
	}
	sort.SliceStable(recs, func(i, j int) bool {
		return recs[i].Started().After(recs[j].Started())
	})
	fakeLedger(t, recs)

	ctx := context.Background()

	// Half one: the count bound really does hide half this outage.
	keys, err := ledger.keys(ctx, oldWindow)
	if err != nil {
		t.Fatal(err)
	}
	truncated := ledger.fetch(ctx, keys)
	seen := 0
	for _, r := range truncated {
		if r.Command == daily && r.Status == opsalert.StatusFailed {
			seen++
		}
	}
	if seen != opsalert.EscalateAt {
		t.Fatalf("the newest %d records hold %d of the %d daily failures, want %d — "+
			"the fixture no longer reproduces the measured read",
			oldWindow, seen, 6, opsalert.EscalateAt)
	}
	if old := opsalert.Streak(truncated, daily, ""); old.Streak != opsalert.EscalateAt || !old.AtLeast {
		t.Errorf("at the old bound: Streak=%d AtLeast=%v, want %d/true",
			old.Streak, old.AtLeast, opsalert.EscalateAt)
	}

	// Half two: what the Lambda grades now, from that same ledger.
	got := capture(t)
	fakeMarkers(t)
	if err := handleTask(ctx, ecsDetail("grade-d0", "STOPPED", "", ptrInt(1),
		strings.Fields(daily))); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1: %v", len(*got), *got)
	}
	msg := (*got)[0]
	// Six, not three, and five days, not two — and no "+", because the success
	// that opened the outage is now inside the window, so both numbers are
	// exact rather than lower bounds.
	if !strings.Contains(msg, "failed 6× in a row over 5d") {
		t.Errorf("send = %q, want a six-failure streak spanning five days", msg)
	}
	for _, bound := range []string{"6×+", "5d+", fmt.Sprintf("%d×", opsalert.EscalateAt)} {
		if strings.Contains(msg, bound) {
			t.Errorf("send = %q, must not report %q: the whole streak and its start are in evidence",
				msg, bound)
		}
	}
}

// ptrInt is the exit-code pointer ecsDetail takes. The tests above each declare
// their own local; this one needs it inside a call.
func ptrInt(n int) *int { return &n }
