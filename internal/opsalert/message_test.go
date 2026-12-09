package opsalert

import (
	"strings"
	"testing"
	"time"
)

func failed(command, logTail string, exit int) *Record {
	return &Record{ID: "t1", Command: command, Status: StatusFailed, ExitCode: &exit, LogTail: logTail}
}

const staleClient = `Usage:
  rosterbot optimize [flags]

fantrax client: fantrax auth client: failed to fetch user info during client initialization: failed to read login response body: fantrax API error STALE_CLIENT: Your browser is using an outdated cached version.`

func TestFormatTask_Started(t *testing.T) {
	v := Verdict{
		Kind:    Started,
		Command: "optimize --matchup --archive-projections",
		Streak:  1,
		Failure: failed("optimize --matchup --archive-projections", staleClient, 1),
	}
	title, body := FormatTask(v)

	if title != "Rosterbot: optimize failed" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{"❌", "--matchup", "exit 1", "STALE_CLIENT"} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q missing %q", body, want)
		}
	}
	// Only the last non-empty line of the tail is quoted, not the usage banner.
	if strings.Contains(body, "Usage:") {
		t.Errorf("body quoted the whole log tail, want only its last line: %q", body)
	}
}

func TestFormatTask_Escalated(t *testing.T) {
	v := Verdict{
		Kind:    Escalated,
		Command: "optimize --matchup",
		Streak:  3,
		Failure: failed("optimize --matchup", "boom", 1),
	}
	title, body := FormatTask(v)
	if title != "Rosterbot: optimize still failing" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{"🔥", "3", "in a row"} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q missing %q", body, want)
		}
	}
}

func TestFormatTask_Recovered(t *testing.T) {
	title, body := FormatTask(Verdict{Kind: Recovered, Command: "shadow", Streak: 11})
	if title != "Rosterbot: shadow recovered" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{"✅", "11 failures"} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q missing %q", body, want)
		}
	}
}

func TestFormatTask_RecoveredSingularFailure(t *testing.T) {
	_, body := FormatTask(Verdict{Kind: Recovered, Command: "grade", Streak: 1})
	if !strings.Contains(body, "1 failure") || strings.Contains(body, "1 failures") {
		t.Errorf("body %q should say %q", body, "1 failure")
	}
}

// None must render nothing at all — the caller uses the empty title as its
// "do not send" signal, so a stray body here becomes a spurious push.
func TestFormatTask_NoneRendersNothing(t *testing.T) {
	title, body := FormatTask(Verdict{Kind: None, Command: "optimize", Streak: 2})
	if title != "" || body != "" {
		t.Errorf("got (%q, %q), want both empty", title, body)
	}
}

// SendPushover truncates silently at 1024 chars, so the cause must be bounded
// before it is appended — otherwise a long tail eats the command and exit code.
func TestFormatTask_CauseIsTruncated(t *testing.T) {
	long := strings.Repeat("x", 5000)
	_, body := FormatTask(Verdict{
		Kind:    Started,
		Command: "optimize",
		Streak:  1,
		Failure: failed("optimize", long, 1),
	})
	if len(body) > MaxCause+200 {
		t.Errorf("body is %d chars, want bounded near MaxCause=%d", len(body), MaxCause)
	}
	if !strings.Contains(body, "…") {
		t.Errorf("truncated body %q should be marked with an ellipsis", body)
	}
	if !strings.Contains(body, "exit 1") {
		t.Errorf("truncation ate the exit code: %q", body)
	}
}

func TestFormatTask_NoLogTail(t *testing.T) {
	v := Verdict{Kind: Started, Command: "grade", Streak: 1, Failure: failed("grade", "", 2)}
	_, body := FormatTask(v)
	if !strings.Contains(body, "exit 2") {
		t.Errorf("body %q missing exit code", body)
	}
	if strings.HasSuffix(body, "\n") {
		t.Errorf("body %q has a dangling newline where the cause would go", body)
	}
}

// A Started verdict with no Failure record should not panic.
func TestFormatTask_StartedWithNilFailure(t *testing.T) {
	_, body := FormatTask(Verdict{Kind: Started, Command: "grade", Streak: 1})
	if !strings.Contains(body, "grade") {
		t.Errorf("body = %q", body)
	}
}

// Under fan-out every tenant fails the same command string, so without the
// tenant in the message two simultaneous outages render identically and the
// second push reads as a duplicate of the first.
func TestFormatTask_NamesTheTenant(t *testing.T) {
	v := Verdict{
		Kind:    Started,
		Command: "optimize --matchup",
		UserID:  "u1abcdef",
		Streak:  1,
		Failure: failed("optimize --matchup", "boom", 1),
	}
	_, body := FormatTask(v)
	if !strings.Contains(body, "u1abcdef") {
		t.Errorf("body = %q, want it to name tenant u1abcdef", body)
	}

	// And an untagged verdict renders exactly as it did before fan-out.
	v.UserID = ""
	if _, plain := FormatTask(v); strings.Contains(plain, "user") {
		t.Errorf("untagged body = %q, want no tenant mention", plain)
	}
}

// A tenant id is a WebAuthn user handle — 64 random bytes — and the whole
// message is silently truncated at 1024 chars by SendPushover, so an unbounded
// id would eat the cause it is supposed to sit beside.
func TestFormatTask_TenantIDIsBounded(t *testing.T) {
	_, body := FormatTask(Verdict{
		Kind:    Started,
		Command: "optimize",
		UserID:  strings.Repeat("u", 500),
		Streak:  1,
		Failure: failed("optimize", "boom", 1),
	})
	if len(body) > 200 {
		t.Errorf("body is %d chars; the tenant id is not bounded: %q", len(body), body)
	}
	if !strings.Contains(body, "boom") {
		t.Errorf("the tenant id ate the cause: %q", body)
	}
}

func TestFormatCrash(t *testing.T) {
	title, body := FormatCrash("optimize --matchup", "abc123", "OutOfMemoryError: Container killed due to memory usage")
	if title != "Rosterbot: optimize died" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{"💀", "no ledger record", "OutOfMemoryError", "abc123"} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q missing %q", body, want)
		}
	}
}

func TestJobName(t *testing.T) {
	tests := map[string]string{
		"optimize --matchup --archive-projections": "optimize",
		"shadow":                "shadow",
		"recap-site --out dist": "recap-site",
		"":                      "task",
		"   ":                   "task",
	}
	for in, want := range tests {
		if got := JobName(in); got != want {
			t.Errorf("JobName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A re-escalation that reads exactly like the one six hours before it is the
// kind an operator swipes away, so the span is what carries the news. The count
// cannot: "failed 2x in a row" is a flap on an hourly job and two days of
// downtime on a daily one.
func TestFormatTask_EscalatedCarriesTheStreakSpan(t *testing.T) {
	tests := []struct {
		name    string
		elapsed time.Duration
		want    string
		absent  string
	}{
		{"a day down", 24 * time.Hour, "over 24h", ""},
		// humanDuration only reaches for days at 48h, so the outage that
		// prompted all this reads "over 44h" — more use on a lock screen than
		// "1d" would be.
		{"the 2026-12-01 outage", 44 * time.Hour, "over 44h", ""},
		{"three days down", 72 * time.Hour, "over 3d", ""},
		{"an hour down", 90 * time.Minute, "over 1h", ""},
		// No span to report: every alert written before Elapsed existed, and
		// any streak whose timestamps cannot be read. The body must read
		// exactly as it did.
		{"span unknown", 0, "", "over"},
		// Below a minute humanDuration renders "<1m", which would read as a
		// bug beside a streak that spans at least two runs.
		{"span below a minute", 30 * time.Second, "", "over"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, body := FormatTask(Verdict{
				Kind:    Escalated,
				Command: "grade",
				Streak:  2,
				Elapsed: tt.elapsed,
				Failure: failed("grade", "boom", 1),
			})
			if tt.want != "" && !strings.Contains(body, tt.want) {
				t.Errorf("body = %q, want it to contain %q", body, tt.want)
			}
			if tt.absent != "" && strings.Contains(body, tt.absent) {
				t.Errorf("body = %q, want no %q in it", body, tt.absent)
			}
		})
	}
}

// A streak whose start is not in evidence must not read as exact. "failed 24x+
// in a row over 2d+" is what is actually known when the ledger slice holds
// nothing but failures.
func TestFormatTask_MarksALowerBoundStreak(t *testing.T) {
	v := Verdict{
		Kind:    Escalated,
		Command: "optimize",
		Streak:  24,
		Elapsed: 47 * time.Hour,
		AtLeast: true,
		Failure: failed("optimize", "boom", 1),
	}
	_, body := FormatTask(v)
	for _, want := range []string{"24\u00d7+", "over 47h+"} {
		if !strings.Contains(body, want) {
			t.Errorf("body = %q, want it to contain %q", body, want)
		}
	}

	// And an exact streak carries no marks at all.
	v.AtLeast = false
	if _, body := FormatTask(v); strings.Contains(body, "+") {
		t.Errorf("body = %q, want no + on an exact streak", body)
	}
}

// The recovered message marks a lower bound the same way the failing one does,
// because the same horizon produces it — see Verdict.AtLeast.
func TestFormatTask_MarksALowerBoundRecovery(t *testing.T) {
	v := Verdict{Kind: Recovered, Command: "recap-site --out dist", Streak: 3, AtLeast: true}
	if _, body := FormatTask(v); !strings.Contains(body, "after 3+ failures") {
		t.Errorf("body = %q, want it to contain %q", body, "after 3+ failures")
	}

	// A bound of one is still plural: "1+ failure" asserts the exact count the
	// "+" has just disclaimed.
	v.Streak = 1
	if _, body := FormatTask(v); !strings.Contains(body, "after 1+ failures") {
		t.Errorf("body = %q, want it to contain %q", body, "after 1+ failures")
	}

	// And an exact recovery carries no mark at all.
	v = Verdict{Kind: Recovered, Command: "recap-site --out dist", Streak: 3}
	if _, body := FormatTask(v); strings.Contains(body, "+") {
		t.Errorf("body = %q, want no lower-bound mark on an exact count", body)
	}
	// One failure, exactly known, stays singular.
	v.Streak = 1
	if _, body := FormatTask(v); !strings.Contains(body, "after 1 failure") {
		t.Errorf("body = %q, want it to contain %q", body, "after 1 failure")
	}
}
