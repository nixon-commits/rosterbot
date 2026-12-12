package opsalert

import (
	"sort"
	"testing"
	"time"
)

func rec(command, status string) Record {
	return Record{ID: command + "-" + status, Command: command, Status: status}
}

// recU is rec for one tenant: the same command string, run by user.
func recU(command, user, status string) Record {
	return Record{ID: command + "-" + user + "-" + status, Command: command, UserID: user, Status: status}
}

// recO is rec for a SUCCESS record carrying an outcome — an exit-0 connect
// run that left the tenant needing to act.
func recO(command, status, outcome string) Record {
	return Record{ID: command + "-" + status + "-" + outcome, Command: command, Status: status, Outcome: outcome}
}

// hist builds a newest-first history for one command from a status string,
// where 'F' is FAILED, 'S' is SUCCESS and 'R' is RUNNING. Left-most is newest.
func hist(command, statuses string) []Record {
	var out []Record
	for _, c := range statuses {
		switch c {
		case 'F':
			out = append(out, rec(command, StatusFailed))
		case 'S':
			out = append(out, rec(command, StatusSuccess))
		case 'R':
			out = append(out, rec(command, StatusRunning))
		}
	}
	return out
}

// outageStart is when the real stale-client outage began, used as the clock
// origin by every timestamped case below. Any fixed instant would do; this one
// makes the replay tests read against the incident they describe.
var outageStart = time.Date(2026, 12, 1, 21, 0, 54, 0, time.UTC)

// histAt is hist with a clock on it. Left-most is still newest, and each record
// to its right started gap earlier — so "FFFF" with an hourly gap is four
// failures spanning three hours, newest last to run.
//
// A clock is what the production ledger always carries (a record's storage key
// is derived from its started_at), so these are the cases that describe real
// behaviour; the untimestamped hist() cases now describe the degraded fallback.
func histAt(command, statuses string, newest time.Time, gap time.Duration) []Record {
	out := hist(command, statuses)
	for i := range out {
		at := newest.Add(-time.Duration(i) * gap)
		out[i].StartedAt = at.Format(time.RFC3339)
		out[i].ID += at.Format("-150405")
	}
	return out
}

// failures returns n FAILED runs of command, gap apart, the first at start and
// in chronological order — one job's whole outage, as the scheduler would have
// produced it.
func failures(command string, start time.Time, gap time.Duration, n int) []Record {
	out := make([]Record, 0, n)
	for i := 0; i < n; i++ {
		at := start.Add(time.Duration(i) * gap)
		out = append(out, Record{
			ID:        command + at.Format("-0102150405"),
			Command:   command,
			Status:    StatusFailed,
			StartedAt: at.Format(time.RFC3339),
		})
	}
	return out
}

// timedRun is rec with a start timestamp on it, for the replays that walk a
// ledger by hand rather than through histAt.
func timedRun(command, status string, at time.Time) Record {
	r := rec(command, status)
	r.ID += at.Format("-0102150405")
	r.StartedAt = at.Format(time.RFC3339)
	return r
}

// push is one alert the Lambda would have sent: handleTask recomputes Streak on
// every ECS stop event and pushes any verdict that is not None.
type push struct {
	at      time.Time
	command string
	kind    Kind
	streak  int
}

// replay feeds runs to Streak in chronological order, prepending each to a
// growing newest-first ledger exactly as the real ledger grows, and returns
// every verdict that would have reached the push channel.
//
// This is the whole point of the package expressed as a test fixture: the
// question is never "what does one call return?" but "how often does an
// operator hear about an outage that is still going?".
func replay(runs []Record) []push {
	var ledger []Record
	var out []push
	for _, r := range runs {
		ledger = append([]Record{r}, ledger...)
		if v := Streak(ledger, r.Command, r.UserID); v.Kind != None {
			out = append(out, push{at: r.Started(), command: r.Command, kind: v.Kind, streak: v.Streak})
		}
	}
	return out
}

// kinds is the verdict sequence out of replay, for tests that pin the exact
// shape of a short outage rather than counting a long one.
func kinds(pushes []push) []Kind {
	out := make([]Kind, 0, len(pushes))
	for _, p := range pushes {
		out = append(out, p.kind)
	}
	return out
}

func sameKinds(got, want []Kind) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestStreak(t *testing.T) {
	tests := []struct {
		name       string
		statuses   string
		gap        time.Duration
		wantKind   Kind
		wantStreak int
	}{
		{"first failure after a success", "FSSS", time.Hour, Started, 1},
		{"first failure ever, no history behind it", "F", time.Hour, Started, 1},
		{"second consecutive failure is silent", "FFSSS", time.Hour, None, 2},
		{"third consecutive failure escalates", "FFFSSS", time.Hour, Escalated, 3},
		{"fourth consecutive failure is silent again", "FFFFSSS", time.Hour, None, 4},
		// Mid-window failures stay quiet however deep the streak gets. Eleven
		// hourly failures span ten hours, which crosses one ReEscalateEvery
		// boundary — at the seventh failure, not the eleventh.
		{"eleventh consecutive hourly failure sits mid-window", "FFFFFFFFFFFSSS", time.Hour, None, 11},
		// Six hours down on a six-hourly job: a whole window old, and the
		// newest failure sits in a later bucket than the one before it.
		{"six hours down re-escalates", "FFSSS", 6 * time.Hour, Escalated, 2},
		{"twelve hours down re-escalates again", "FFFFSSS", 6 * time.Hour, Escalated, 4},
		// A daily job cannot reach EscalateAt inside two days, which is why
		// the count alone left every daily command of the 2026-12-01 outage on
		// one Started for 44 hours. One day down now re-escalates on its own.
		{"second daily failure is a day of downtime", "FFSSS", 24 * time.Hour, Escalated, 2},
		{"success after failures recovers", "SFFFSS", time.Hour, Recovered, 3},
		{"success after a success says nothing", "SSSS", time.Hour, None, 0},
		{"single success, no history", "S", time.Hour, None, 0},
		{"no history at all", "", time.Hour, None, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Streak(histAt("optimize", tt.statuses, outageStart, tt.gap), "optimize", "")
			if got.Kind != tt.wantKind {
				t.Errorf("Kind = %v, want %v", got.Kind, tt.wantKind)
			}
			if got.Streak != tt.wantStreak {
				t.Errorf("Streak = %d, want %d", got.Streak, tt.wantStreak)
			}
			if got.Command != "optimize" {
				t.Errorf("Command = %q, want %q", got.Command, "optimize")
			}
		})
	}
}

// RUNNING records are the start-of-run ledger write, later overwritten at the
// same key by the terminal write. An in-flight run must not break a streak.
func TestStreak_IgnoresRunningRecords(t *testing.T) {
	got := Streak(hist("optimize", "RFFRFSS"), "optimize", "")
	if got.Kind != Escalated || got.Streak != 3 {
		t.Fatalf("got Kind=%v Streak=%d, want Escalated/3", got.Kind, got.Streak)
	}
}

// Interleaved jobs share one ledger; each command owns its own streak.
func TestStreak_OtherCommandsDoNotContaminate(t *testing.T) {
	recs := []Record{
		rec("optimize", StatusFailed),
		rec("grade", StatusFailed),
		rec("shadow", StatusFailed),
		rec("optimize", StatusSuccess),
		rec("grade", StatusFailed),
	}
	got := Streak(recs, "optimize", "")
	if got.Kind != Started || got.Streak != 1 {
		t.Fatalf("optimize: got Kind=%v Streak=%d, want Started/1", got.Kind, got.Streak)
	}
	if g := Streak(recs, "grade", ""); g.Streak != 2 || g.Kind != None {
		t.Fatalf("grade: got Kind=%v Streak=%d, want None/2", g.Kind, g.Streak)
	}
}

// Under per-tenant fan-out every tenant runs the *same command string*, so a
// command-only history interleaves them. A tenant failing every single run then
// grades as healthy, because its neighbours' successes break its streak — the
// alerting inverts, and does so while still compiling, running and reporting
// green.
func TestStreak_TenantsDoNotContaminateEachOther(t *testing.T) {
	// Three hourly rounds of one command across three tenants; b fails every
	// round, a and c succeed every round. Ledger is newest-first.
	var ledger []Record
	prepend := func(r Record) { ledger = append([]Record{r}, ledger...) }
	for i := 0; i < EscalateAt; i++ {
		prepend(recU("optimize", "a", StatusSuccess))
		prepend(recU("optimize", "b", StatusFailed))
		prepend(recU("optimize", "c", StatusSuccess))
	}

	v := Streak(ledger, "optimize", "b")
	if v.Kind != Escalated || v.Streak != EscalateAt {
		t.Errorf("tenant b: Kind=%v Streak=%d, want Escalated/%d", v.Kind, v.Streak, EscalateAt)
	}
	if v.UserID != "b" {
		t.Errorf("tenant b: UserID = %q, want %q", v.UserID, "b")
	}
	if v.Failure == nil || v.Failure.UserID != "b" {
		t.Errorf("tenant b: Failure = %+v, want b's own failing record", v.Failure)
	}
	for _, u := range []string{"a", "c"} {
		if g := Streak(ledger, "optimize", u); g.Kind != None || g.Streak != 0 {
			t.Errorf("tenant %s: Kind=%v Streak=%d, want None/0", u, g.Kind, g.Streak)
		}
	}
}

// The production ledger predates the tenant field: every record in it has an
// empty user_id. Those must keep grading exactly as they did, rather than
// collapsing into one bogus tenant or dropping out of every history.
func TestStreak_UntaggedHistoryStillGrades(t *testing.T) {
	if v := Streak(hist("optimize", "FFFSS"), "optimize", ""); v.Kind != Escalated || v.Streak != 3 {
		t.Errorf("Kind=%v Streak=%d, want Escalated/3", v.Kind, v.Streak)
	}
}

// The cutover ledger holds both: legacy untagged records and fanned-out tagged
// ones. A tagged tenant's successes must not break the untagged history's
// streak, which is the same contamination one direction over.
func TestStreak_TaggedRecordsDoNotBreakTheUntaggedStreak(t *testing.T) {
	ledger := []Record{
		recU("optimize", "a", StatusSuccess),
		rec("optimize", StatusFailed),
		recU("optimize", "a", StatusSuccess),
		rec("optimize", StatusFailed),
		recU("optimize", "a", StatusSuccess),
		rec("optimize", StatusFailed),
	}
	if v := Streak(ledger, "optimize", ""); v.Kind != Escalated || v.Streak != 3 {
		t.Errorf("untagged: Kind=%v Streak=%d, want Escalated/3", v.Kind, v.Streak)
	}
	if v := Streak(ledger, "optimize", "a"); v.Kind != None || v.Streak != 0 {
		t.Errorf("tenant a: Kind=%v Streak=%d, want None/0", v.Kind, v.Streak)
	}
}

// The failing record is carried through so the caller can quote its log tail.
func TestStreak_CarriesTheFailingRecord(t *testing.T) {
	exit := 1
	recs := []Record{
		{ID: "task-a", Command: "optimize", Status: StatusFailed, ExitCode: &exit, LogTail: "boom"},
		{ID: "task-b", Command: "optimize", Status: StatusSuccess},
	}
	got := Streak(recs, "optimize", "")
	if got.Failure == nil {
		t.Fatal("Failure is nil, want the newest failed record")
	}
	if got.Failure.ID != "task-a" || got.Failure.LogTail != "boom" {
		t.Errorf("Failure = %+v, want task-a/boom", *got.Failure)
	}
}

func TestStreak_RecoveredCarriesNoFailingRecord(t *testing.T) {
	got := Streak(hist("optimize", "SFF"), "optimize", "")
	if got.Kind != Recovered {
		t.Fatalf("Kind = %v, want Recovered", got.Kind)
	}
	if got.Failure != nil {
		t.Errorf("Failure = %+v, want nil on recovery", *got.Failure)
	}
}

// Replay of the real 2026-07-01 incident: 11 consecutive hourly optimize
// failures, one shadow failure, then recovery. The whole point of the streak
// design is that this produces a handful of pushes, not twelve.
func TestStreak_ReplaysTheRealIncident(t *testing.T) {
	const optimize = "optimize --matchup --archive-projections"

	start := time.Date(2026, 7, 1, 17, 0, 0, 0, time.UTC)

	// Ledger grows newest-first, so prepend as the outage progresses.
	var ledger []Record
	prepend := func(r Record) { ledger = append([]Record{r}, ledger...) }

	// Healthy history before the incident, hourly back from the first failure.
	for i := 1; i <= 5; i++ {
		prepend(timedRun(optimize, StatusSuccess, start.Add(-time.Duration(i)*time.Hour)))
	}

	var pushes []Kind
	record := func(command string) {
		if v := Streak(ledger, command, ""); v.Kind != None {
			pushes = append(pushes, v.Kind)
		}
	}

	// 17:00Z..23:00Z — seven hourly optimize failures.
	for i := 0; i < 7; i++ {
		prepend(timedRun(optimize, StatusFailed, start.Add(time.Duration(i)*time.Hour)))
		record(optimize)
	}
	// 23:41Z — shadow fails once, its own streak.
	prepend(timedRun("shadow", StatusFailed, start.Add(6*time.Hour+41*time.Minute)))
	record("shadow")
	// 00:00Z..03:00Z — four more optimize failures.
	for i := 7; i < 11; i++ {
		prepend(timedRun(optimize, StatusFailed, start.Add(time.Duration(i)*time.Hour)))
		record(optimize)
	}
	// 04:00Z — optimize recovers.
	prepend(timedRun(optimize, StatusSuccess, start.Add(11*time.Hour)))
	record(optimize)

	// Five pushes, not four: the ten-hour outage crosses one bucket boundary,
	// at 00:00Z — after the shadow failure, which is why the re-escalation
	// comes fourth. That single extra push is the whole behaviour change on an
	// hourly job: the mid-bucket failures are still silent, so a ten-hour
	// outage costs three pushes rather than twelve.
	want := []Kind{Started, Escalated, Started, Escalated, Recovered}
	if len(pushes) != len(want) {
		t.Fatalf("got %d pushes %v, want %d %v", len(pushes), pushes, len(want), want)
	}
	for i := range want {
		if pushes[i] != want[i] {
			t.Errorf("push %d = %v, want %v", i, pushes[i], want[i])
		}
	}

	// And the recovery reports the true streak length.
	if v := Streak(ledger, optimize, ""); v.Streak != 11 {
		t.Errorf("recovered streak = %d, want 11", v.Streak)
	}
}

// TestStreak_FlappingTenantFaultsDoNotDefeatEscalation is rosterbot-cnn9's
// stronger variant: a connect that fails for an operator-actionable reason
// (an unreachable Fantrax, no proven cookie) exits non-zero and pages, but
// login_challenge_or_timeout — the SAME class an unreachable Fantrax produces
// — routes to the tenant and exits 0. During one continuous outage that
// alternates between the two, every SUCCESS row used to break the failure
// streak and EscalateAt was never reached. With the outcome dropped from
// grading, the three operator failures still count as three in a row.
func TestStreak_FlappingTenantFaultsDoNotDefeatEscalation(t *testing.T) {
	const cmd = "connect --user u1"
	recs := []Record{ // newest first
		rec(cmd, StatusFailed),
		recO(cmd, StatusSuccess, OutcomeTenantActionable),
		rec(cmd, StatusFailed),
		recO(cmd, StatusSuccess, OutcomeTenantActionable),
		rec(cmd, StatusFailed), // oldest
	}
	got := Streak(recs, cmd, "")
	if got.Kind != Escalated || got.Streak != 3 {
		t.Fatalf("Kind=%v Streak=%d, want Escalated/3 — a flapping outage must still escalate",
			got.Kind, got.Streak)
	}
}

// TestStreak_NewestTenantActionableSuccessIsNoneNotRecovered is the bead's
// headline case: the newest row is an exit-0 connect that demoted the tenant,
// sitting on top of an operator failure. It must not read as a recovery —
// that run said nothing about whether the operator-facing outage cleared.
func TestStreak_NewestTenantActionableSuccessIsNoneNotRecovered(t *testing.T) {
	const cmd = "connect --user u1"
	recs := []Record{ // newest first
		recO(cmd, StatusSuccess, OutcomeTenantActionable),
		rec(cmd, StatusFailed),
	}
	got := Streak(recs, cmd, "")
	if got.Kind != None {
		t.Fatalf("Kind = %v, want None (not Recovered): an exit-0 tenant-actionable run is not "+
			"evidence the operator-facing outage recovered", got.Kind)
	}
}

// TestStreak_OrdinarySuccessStillRecovers is the ABSENCE assertion: a plain
// SUCCESS with no outcome set — every record ever written before this bead,
// and every non-connect command today — must be untouched by the new
// handling and keep recovering exactly as before.
func TestStreak_OrdinarySuccessStillRecovers(t *testing.T) {
	const cmd = "connect --user u1"
	recs := []Record{ // newest first
		rec(cmd, StatusSuccess),
		rec(cmd, StatusFailed),
	}
	got := Streak(recs, cmd, "")
	if got.Kind != Recovered || got.Streak != 1 {
		t.Fatalf("Kind=%v Streak=%d, want Recovered/1", got.Kind, got.Streak)
	}
}

// TestStreak_OnlyTenantActionableSuccessesIsAlwaysNone: a tenant who has never
// had an operator-actionable connect failure, only ever tenant faults, must
// never read as Started/Escalated/Recovered — there is no operator-facing
// streak underneath these runs at all.
func TestStreak_OnlyTenantActionableSuccessesIsAlwaysNone(t *testing.T) {
	const cmd = "connect --user u1"
	recs := []Record{ // newest first
		recO(cmd, StatusSuccess, OutcomeTenantActionable),
		recO(cmd, StatusSuccess, OutcomeTenantActionable),
		recO(cmd, StatusSuccess, OutcomeTenantActionable),
	}
	for i := range recs {
		if got := Streak(recs[i:], cmd, ""); got.Kind != None {
			t.Errorf("record %d: Kind = %v, want None", i, got.Kind)
		}
	}
}

// ReEscalateEvery is what the 2026-12-01 outage measured the absence of: 12
// alert markers appeared in the first 18 hours and then none at all for the
// remaining 25.7 hours, across 26 further failing runs. Every one of these
// cadences used to go silent after at most two pushes however long it ran.
//
// The counts are exact rather than lower bounds. A repeating alert's whole risk
// is becoming noise, so the test that proves it repeats is also the test that
// proves it repeats no faster than the clock allows.
func TestStreak_OngoingOutageKeepsPagingAtEveryCadence(t *testing.T) {
	const span = 44 * time.Hour // the measured length of the outage

	tests := []struct {
		name  string
		gap   time.Duration
		runs  int
		want  int // pushes over the whole outage
		kinds []Kind
	}{
		// The headline case the audit asked for: 45 failures, 44 hours.
		// Started, the count escalation at the third failure, then one push
		// per six-hour window for the rest of it.
		{"hourly job, 45 failures", time.Hour, 45, 8, nil},
		{"two-hourly job, 23 failures", 2 * time.Hour, 23, 8, nil},
		// At a gap of exactly ReEscalateEvery every run opens its own window,
		// so this cadence pages on every failure. That is the bound working as
		// stated — at most one push per window — not a flood: it is four
		// pushes a day for a job that is down all day.
		{"six-hourly job, 8 failures", 6 * time.Hour, 8, 8, nil},
		// The case the count-only rule could never serve. Two failures never
		// reach EscalateAt, so each of the eleven daily commands in the real
		// outage got one Started and nothing else for 44 hours.
		{"daily job, 2 failures", 24 * time.Hour, 2, 2, []Kind{Started, Escalated}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pushes := replay(failures("optimize", outageStart, tt.gap, tt.runs))

			if len(pushes) != tt.want {
				t.Errorf("got %d pushes %v, want %d", len(pushes), kinds(pushes), tt.want)
			}
			// The task's headline assertion, applied wherever the job ran
			// often enough for it to mean anything: a daily job that launched
			// twice in 44 hours cannot push more than twice, and two is
			// already one more than the old contract gave it.
			if tt.runs > 2 && len(pushes) <= 2 {
				t.Errorf("got %d pushes over %s; an outage this long must outlive its first escalation",
					len(pushes), span)
			}
			if tt.kinds != nil && !sameKinds(kinds(pushes), tt.kinds) {
				t.Errorf("kinds = %v, want %v", kinds(pushes), tt.kinds)
			}

			// No push at all after hour 18 is exactly what the audit measured.
			var late int
			for _, p := range pushes {
				if p.at.Sub(outageStart) >= 18*time.Hour {
					late++
				}
			}
			if late == 0 {
				t.Errorf("no push after hour 18 of a %s outage; that is the measured defect", span)
			}

			// And no silent stretch longer than two windows plus one run. Two
			// rather than one, because the first repeat waits for both a whole
			// window of outage and the next boundary after it — and the
			// channel can only speak when a job runs.
			worst := 2*ReEscalateEvery + tt.gap
			prev := outageStart
			for _, p := range pushes {
				if quiet := p.at.Sub(prev); quiet > worst {
					t.Errorf("quiet for %s before the push at +%s, want at most %s",
						quiet, p.at.Sub(outageStart), worst)
				}
				prev = p.at
			}
		})
	}
}

// The mirror-image assertion, and the one that decides whether this change is
// safe: an ordinary flap must cost exactly what it cost before. A streak that
// stays inside one ReEscalateEvery window and never reaches EscalateAt is
// byte-identical to the old behaviour — one Started, then a Recovered.
func TestStreak_OrdinaryFlapStaysQuiet(t *testing.T) {
	const cmd = "optimize"

	tests := []struct {
		name     string
		gap      time.Duration
		runs     int
		recovers bool
		want     []Kind
	}{
		{"one failure, then recovery", time.Hour, 1, true, []Kind{Started, Recovered}},
		{"two failures an hour apart, then recovery", time.Hour, 2, true, []Kind{Started, Recovered}},
		{"two failures a minute apart, then recovery", time.Minute, 2, true, []Kind{Started, Recovered}},
		// Three is EscalateAt, which pages exactly once as it always has.
		{"three failures inside one window", time.Hour, 3, true, []Kind{Started, Escalated, Recovered}},
		// Five hourly failures span four hours: still one window, so still
		// two pushes. This is the row that would catch a re-escalation
		// mistakenly keyed on the count.
		{"five failures inside one window", time.Hour, 5, false, []Kind{Started, Escalated}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runs := failures(cmd, outageStart, tt.gap, tt.runs)
			if tt.recovers {
				last := runs[len(runs)-1].Started()
				runs = append(runs, timedRun(cmd, StatusSuccess, last.Add(tt.gap)))
			}
			if got := kinds(replay(runs)); !sameKinds(got, tt.want) {
				t.Errorf("kinds = %v, want %v", got, tt.want)
			}
		})
	}
}

// A record whose started_at cannot be read carries no clock, so the windows are
// counted in runs instead of hours. This is a degraded path — every production
// record has a timestamp, because its storage key is derived from one — but it
// must still repeat, since the one failure mode that matters here is silence.
func TestStreak_WithNoClockTheWindowsAreCountedInRuns(t *testing.T) {
	tests := []struct {
		failures int
		want     Kind
	}{
		{1, Started},
		{2, None},
		{3, Escalated}, // EscalateAt
		{4, None},
		{5, None},
		{6, Escalated}, // the next window of EscalateAt runs
		{7, None},
		{9, Escalated},
		{11, None},
		{12, Escalated},
	}
	for _, tt := range tests {
		statuses := ""
		for i := 0; i < tt.failures; i++ {
			statuses += "F"
		}
		t.Run(statuses, func(t *testing.T) {
			got := Streak(hist("optimize", statuses+"SS"), "optimize", "")
			if got.Kind != tt.want || got.Streak != tt.failures {
				t.Errorf("%d failures with no clock: Kind=%v Streak=%d, want %v/%d",
					tt.failures, got.Kind, got.Streak, tt.want, tt.failures)
			}
		})
	}
}

// A streak must not be re-escalated by a clock it cannot trust end to end. One
// unreadable timestamp anywhere in the comparison drops the whole streak to
// counting runs, rather than comparing an hour window against a run window.
func TestStreak_MixedClockFallsBackRatherThanComparingUnits(t *testing.T) {
	const cmd = "optimize"
	// Four failures a day apart — which would re-escalate on the clock — but
	// the second-newest carries no timestamp at all.
	runs := failures(cmd, outageStart, 24*time.Hour, 4)
	runs[2].StartedAt = ""

	ledger := []Record{runs[3], runs[2], runs[1], runs[0]} // newest first
	v := Streak(ledger, cmd, "")
	if v.Kind != None {
		t.Errorf("Kind = %v, want None: four runs is not a multiple of EscalateAt and the clock is broken", v.Kind)
	}
	// Elapsed is unaffected, and that is the right split: the span needs only
	// the streak's two ends, while re-escalation needs the record it is
	// comparing against as well.
	if v.Elapsed != 72*time.Hour {
		t.Errorf("Elapsed = %s, want 72h from the streak's two readable ends", v.Elapsed)
	}
}

// Elapsed is what makes a repeated Escalated readable: the count alone says
// "2x in a row", which is a flap on an hourly job and two days down on a daily
// one.
func TestStreak_CarriesTheStreakSpan(t *testing.T) {
	const cmd = "grade"
	runs := failures(cmd, outageStart, 24*time.Hour, 2)
	ledger := []Record{runs[1], runs[0]}

	v := Streak(ledger, cmd, "")
	if v.Elapsed != 24*time.Hour {
		t.Errorf("Elapsed = %s, want 24h", v.Elapsed)
	}
	// A one-failure streak has no span to report.
	if v := Streak(ledger[1:], cmd, ""); v.Elapsed != 0 {
		t.Errorf("Elapsed = %s, want 0 on the first failure", v.Elapsed)
	}
}

// TestStreak_ReplaysTheStaleClientOutage is the regression test for the
// 2026-12-01 incident, at the shape the audit measured: 45 failing runs across
// 11 distinct commands over 44 hours, with one hourly-windowed job and ten
// daily ones.
//
// Two things are asserted, and the second is the one the old contract failed.
// Every command keeps paging, and every command pages again after hour 18 —
// the point at which the real alert channel went quiet and stayed quiet for
// the remaining 25.7 hours.
//
// It also records the one bound this design cannot cross: the push channel can
// only speak when a job runs, so the hourly job is silent through its own
// 11-hour overnight window no matter what the clock says. Catching a job that
// has stopped running at all is the heartbeat check's work, not this one's.
func TestStreak_ReplaysTheStaleClientOutage(t *testing.T) {
	const (
		commands = 11
		hourly   = "optimize --archive-projections"
	)
	span := 44 * time.Hour

	var runs []Record
	// The hourly job runs 14:00-03:00 UTC only (infra's Lineup cron), which
	// over 44 hours from 21:00Z is 25 runs.
	for h := time.Duration(0); h <= span; h += time.Hour {
		at := outageStart.Add(h)
		if hr := at.Hour(); hr > 3 && hr < 14 {
			continue // outside the lineup window; nothing launches
		}
		runs = append(runs, timedRun(hourly, StatusFailed, at))
	}
	if len(runs) != 25 {
		t.Fatalf("fixture: hourly job has %d runs, want 25", len(runs))
	}
	// Ten daily commands, staggered through the day, two failures each.
	daily := []string{
		"gs-check", "waivers", "grade", "transactions", "claims",
		"archive", "team-values", "projection-site", "version-check", "prospects",
	}
	for i, cmd := range daily {
		first := outageStart.Add(time.Duration(i) * 20 * time.Minute)
		runs = append(runs, failures(cmd, first, 24*time.Hour, 2)...)
	}
	if len(runs) != 45 {
		t.Fatalf("fixture: %d failing runs, want the measured 45", len(runs))
	}

	sort.SliceStable(runs, func(i, j int) bool {
		if !runs[i].Started().Equal(runs[j].Started()) {
			return runs[i].Started().Before(runs[j].Started())
		}
		return runs[i].ID < runs[j].ID
	})

	pushes := replay(runs)
	if len(pushes) <= 2 {
		t.Fatalf("got %d pushes for a 44h outage across %d commands", len(pushes), commands)
	}

	// Per command: it must page at all, and it must page again past hour 18.
	type tally struct{ total, late int }
	per := map[string]*tally{}
	for _, p := range pushes {
		if per[p.command] == nil {
			per[p.command] = &tally{}
		}
		per[p.command].total++
		if p.at.Sub(outageStart) >= 18*time.Hour {
			per[p.command].late++
		}
	}
	if len(per) != commands {
		t.Errorf("%d commands pushed, want all %d", len(per), commands)
	}
	for _, cmd := range append([]string{hourly}, daily...) {
		got := per[cmd]
		if got == nil {
			t.Errorf("%s: no push at all", cmd)
			continue
		}
		if got.total < 2 {
			t.Errorf("%s: %d push, want at least 2 over %s", cmd, got.total, span)
		}
		if got.late == 0 {
			t.Errorf("%s: %d pushes but none after hour 18 — the measured defect", cmd, got.total)
		}
	}
}

// streakAt builds a failure streak from explicit start times, newest first, so
// a test can place a bucket boundary exactly where it wants one.
func streakAt(command string, times ...time.Time) []Record {
	out := make([]Record, 0, len(times))
	for _, at := range times {
		out = append(out, Record{
			ID:        command + at.Format("-0102150405"),
			Command:   command,
			Status:    StatusFailed,
			StartedAt: at.Format(time.RFC3339),
		})
	}
	return out
}

// The bucket is a function of a failure's own timestamp, so a streak old enough
// to qualify re-escalates on the absolute boundary wherever its own first
// failure happened to fall. Four failures in each case, because three would
// escalate on EscalateAt and prove nothing.
func TestStreak_ReEscalatesOnTheAbsoluteBoundary(t *testing.T) {
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time {
		return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
	}

	tests := []struct {
		name  string
		times []time.Time // newest first
		want  Kind
	}{
		// 12:00Z opens a new bucket and the streak is eight hours old.
		{"newest failure crosses the boundary", []time.Time{at(12, 0), at(11, 0), at(10, 0), at(4, 0)}, Escalated},
		// Both sit inside [06:00, 12:00), however old the streak is.
		{"both failures sit in one bucket", []time.Time{at(11, 0), at(10, 0), at(9, 0), at(3, 0)}, None},
		// The guard that keeps a flap quiet: the boundary was crossed, but the
		// outage is two hours old, so it has not earned a repeat yet.
		{"crosses, but younger than a window", []time.Time{at(12, 0), at(11, 0), at(10, 30), at(10, 0)}, None},
		// Exactly one window old, on a boundary: the bound is inclusive.
		{"exactly one window old", []time.Time{at(12, 0), at(11, 0), at(7, 0), at(6, 0)}, Escalated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Streak(streakAt("optimize", tt.times...), "optimize", "")
			if got.Kind != tt.want {
				t.Errorf("Kind = %v, want %v (streak=%d, elapsed=%s)",
					got.Kind, tt.want, got.Streak, got.Elapsed)
			}
		})
	}
}

// TestStreak_SaturatedLedgerWindowStillReEscalates is why the buckets are
// absolute rather than measured from the streak's first failure.
//
// opsnotify hands Streak a bounded slice of the ledger (StreakHorizon, and
// opsnotify/ledger.go's ledgerCap behind it), so an outage longer than that
// window arrives TRUNCATED: the oldest failure Streak can see slides forward by
// one run for every run that lands. A window measured from that record stops
// widening the moment the slice saturates, and a frozen window re-escalates
// either on every single run or never again. The window is a horizon rather
// than a count of records now, which moved it from under three days to ~16 —
// further out, and just as saturable, which is why this test fixes a tiny slice
// rather than any particular production bound.
//
// This replays a ten-day hourly outage through a deliberately tiny slice and
// asserts the repeats keep the clock's pace rather than the slice's.
func TestStreak_SaturatedLedgerWindowStillReEscalates(t *testing.T) {
	const (
		window = 24      // records opsnotify would hand over
		runs   = 10 * 24 // a ten-day hourly outage
	)

	var ledger []Record
	var pushes []push
	for _, r := range failures("optimize", outageStart, time.Hour, runs) {
		ledger = append([]Record{r}, ledger...)
		if len(ledger) > window {
			ledger = ledger[:window]
		}
		if v := Streak(ledger, r.Command, r.UserID); v.Kind != None {
			pushes = append(pushes, push{at: r.Started(), command: r.Command, kind: v.Kind, streak: v.Streak})
		}
	}

	// Four buckets a day for ten days, give or take the first. Both bounds
	// matter: too few means the pacing froze, too many means it degenerated
	// into one push per run.
	if len(pushes) < 38 || len(pushes) > 44 {
		t.Fatalf("got %d pushes over %d hourly runs behind a %d-record window, want about 40",
			len(pushes), runs, window)
	}

	// The reported streak is capped by the slice, which is the truncation the
	// absolute buckets have to survive. If this ever reports more than the
	// window, the fixture has stopped reproducing the real read.
	if last := pushes[len(pushes)-1]; last.streak != window {
		t.Errorf("last push reported streak=%d, want the slice's cap of %d", last.streak, window)
	}

	// And nothing froze: no silent stretch beyond two windows plus a run, over
	// an outage more than five times longer than the slice can see.
	worst := 2*ReEscalateEvery + time.Hour
	prev := outageStart
	for _, p := range pushes {
		if quiet := p.at.Sub(prev); quiet > worst {
			t.Errorf("quiet for %s before the push at +%s, want at most %s",
				quiet, p.at.Sub(outageStart), worst)
		}
		prev = p.at
	}
}

// AtLeast is what keeps a truncated streak honest. The caller reads a bounded
// slice of the ledger, so an outage that outlives the slice has no visible
// start — and reporting the slice's own length as though it were the outage's
// would read as precise while being wrong by days.
func TestStreak_MarksAWindowCappedStreakAsALowerBound(t *testing.T) {
	const cmd = "optimize"
	runs := failures(cmd, outageStart, time.Hour, 8)

	// Newest first, nothing but failures: this is what a saturated slice
	// looks like from inside Streak.
	capped := make([]Record, 0, len(runs))
	for i := len(runs) - 1; i >= 0; i-- {
		capped = append(capped, runs[i])
	}
	if v := Streak(capped, cmd, ""); !v.AtLeast {
		t.Errorf("AtLeast = false for a slice holding nothing but failures (streak=%d)", v.Streak)
	}

	// With a success behind it the streak's start IS in evidence, so the
	// numbers are exact and must not be marked.
	withStart := append(capped, timedRun(cmd, StatusSuccess, outageStart.Add(-time.Hour)))
	v := Streak(withStart, cmd, "")
	if v.AtLeast {
		t.Errorf("AtLeast = true although a success sits behind the streak (streak=%d)", v.Streak)
	}
	if v.Streak != 8 || v.Elapsed != 7*time.Hour {
		t.Errorf("Streak=%d Elapsed=%s, want 8/7h", v.Streak, v.Elapsed)
	}
}

// A recovery is a lower bound too, and at the end of the outage the Escalated
// path cannot see. The success that ENDED it is in hand — it is why the verdict
// exists — but the one that BEGAN it can sit past the horizon, and a weekly job
// is exactly that shape: TestStreakHorizon_ReachesAWeeklyJobsEscalation pins
// that the horizon reaches the third consecutive failure and deliberately not
// the success behind it. Unmarked, the recovery alert then reports the slice's
// depth in the voice of a measurement.
func TestStreak_MarksARecoveryWithNoVisibleStartAsALowerBound(t *testing.T) {
	const cmd = "recap-site --out dist"
	// Newest first: this week's success, then every weekly failure the horizon
	// held, and nothing older.
	got := Streak(histAt(cmd, "SFFF", outageStart, 7*24*time.Hour), cmd, "")
	if got.Kind != Recovered || got.Streak != 3 {
		t.Fatalf("Kind=%v Streak=%d, want Recovered/3", got.Kind, got.Streak)
	}
	if !got.AtLeast {
		t.Error("AtLeast = false, want true: the slice holds no success behind the " +
			"streak, so three is all that can be proven and the alert must not read as exact")
	}

	// A streak bounded by a success at BOTH ends is a measurement, and stays one.
	got = Streak(histAt(cmd, "SFFFS", outageStart, 7*24*time.Hour), cmd, "")
	if got.Kind != Recovered || got.Streak != 3 {
		t.Fatalf("Kind=%v Streak=%d, want Recovered/3", got.Kind, got.Streak)
	}
	if got.AtLeast {
		t.Error("AtLeast = true, want false: the success that began this outage is in " +
			"the slice, so the count is exact")
	}
}

// TestStreakHorizon pins the arithmetic the read is bounded by, because the
// bound it replaced went wrong exactly here: its comment stated a rate
// ("~26 runs/day") that nothing asserted, and when the real rate reached 68.2
// the comment stayed true-looking while the window silently shrank to under
// three days. A horizon derived from the declared cadences cannot drift that
// way, but it CAN be mis-derived, so the derivation is the thing to pin.
func TestStreakHorizon(t *testing.T) {
	const (
		hourly = 13 * 3600      // the real hourlyGap: 11h overnight window + 2h
		daily  = 26 * 3600      // 24h + 2h slack
		weekly = 8 * 24 * 3600  // 7d + 1d slack
		absurd = 20 * 24 * 3600 // a cadence nobody declares, to prove nothing is capped here
	)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	for _, tt := range []struct {
		name string
		gaps []int
		want time.Duration
		why  string
	}{{
		name: "the live table is sized by its slowest job",
		gaps: []int{hourly, daily, weekly, daily, hourly},
		// Two of the weekly job's 8-day gaps: enough to reach the third
		// consecutive failure of the slowest thing that runs.
		want: 16 * 24 * time.Hour,
		why:  "the two weekly jobs are what the horizon has to cover",
	}, {
		name: "without the weekly jobs the floor is what binds",
		gaps: []int{hourly, daily},
		// Two daily gaps is 52h, which is barely better than the count window
		// this replaced; the floor is there so the common case is not graded
		// by a two-day memory.
		want: minStreakSpan,
		why:  "2 x 26h is 52h, under the floor",
	}, {
		name: "no cadence table at all still reads a usable window",
		gaps: nil,
		// The failure path runs without JOB_SCHEDULES. Deriving the span from
		// an empty table gives zero, and a zero-length window means the
		// Lambda grades every failure against no history whatsoever.
		want: minStreakSpan,
		why:  "an empty table must not collapse the window to nothing",
	}, {
		name: "a slower cadence than any declared today widens it",
		gaps: []int{daily, absurd},
		want: 40 * 24 * time.Hour,
		why:  "the span follows the table rather than a number written here",
	}} {
		t.Run(tt.name, func(t *testing.T) {
			var scheds []Schedule
			for i, g := range tt.gaps {
				scheds = append(scheds, Schedule{Command: string(rune('a' + i)), MaxGapSeconds: g})
			}
			got := StreakHorizon(scheds, now)
			if want := now.Add(-tt.want); !got.Equal(want) {
				t.Errorf("StreakHorizon = %s (%s back), want %s (%s back) — %s",
					got, now.Sub(got), want, tt.want, tt.why)
			}
		})
	}
}

// The horizon exists to reach the EscalateAt'th consecutive failure of the
// slowest declared schedule, so that every rung of the ladder is reachable for
// every job. That is a claim about Streak, not only about arithmetic, so it is
// asserted through Streak: three weekly failures inside the horizon escalate,
// where the count window they replaced could not see a weekly job's own
// previous run and graded every failure as a first one.
func TestStreakHorizon_ReachesAWeeklyJobsEscalation(t *testing.T) {
	const cmd = "recap-site --out dist"
	weekly := []Schedule{{Command: cmd, MaxGapSeconds: 8 * 24 * 3600}}
	now := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	cutoff := StreakHorizon(weekly, now)

	// Three consecutive Monday failures, newest first, and the success behind
	// them one week further back.
	var hist []Record
	for i := 0; i < 3; i++ {
		hist = append(hist, timedRun(cmd, StatusFailed, now.Add(-time.Duration(i)*7*24*time.Hour)))
	}
	behind := timedRun(cmd, StatusSuccess, now.Add(-3*7*24*time.Hour))

	for _, r := range hist {
		if r.Started().Before(cutoff) {
			t.Fatalf("failure at %s falls outside the horizon (%s); the third weekly "+
				"failure must be reachable or a weekly job can never escalate",
				r.Started(), cutoff)
		}
	}
	// And the success behind it does NOT fit, by design: one more cadence gap
	// would cost more records than the Lambda can read. AtLeast is what says
	// so in the alert.
	if !behind.Started().Before(cutoff) {
		t.Errorf("the success behind the streak is inside the horizon (%s); "+
			"StreakHorizon has grown a gap it cannot pay for", cutoff)
	}

	v := Streak(hist, cmd, "")
	if v.Kind != Escalated || v.Streak != 3 {
		t.Errorf("Kind=%v Streak=%d, want Escalated/3", v.Kind, v.Streak)
	}
	if !v.AtLeast {
		t.Error("AtLeast = false, but the success behind this streak is past the horizon")
	}
}
