// Package opsalert decides whether a finished job run is worth waking an
// operator for, and renders the message when it is.
//
// It is a stdlib-only leaf on purpose. The only consumer is the opsnotify
// Lambda, and internal/lineupapi — where the run ledger's wire types live —
// transitively pulls internal/fantrax and therefore chromedp. A notification
// Lambda has no business carrying a headless browser, so Record redeclares the
// fields this package needs and contract_test.go guards the duplication.
//
// Everything here is pure: the Lambda fetches, opsalert judges.
package opsalert

import "time"

// Ledger record statuses, as written by the run-ledger command in entrypoint.sh.
const (
	StatusRunning = "RUNNING"
	StatusSuccess = "SUCCESS"
	StatusFailed  = "FAILED"
)

// Record is the subset of a run ledger record the alerting logic needs. The
// json tags mirror internal/lineupapi.RunDetail's wire contract.
//
// StartedAt is RFC3339 UTC and is what the heartbeat check reads to answer "when
// did this job last launch?" — see heartbeat.go. Streak reads it for exactly one
// purpose: how long an ongoing streak has been failing, which is what paces
// re-escalation (see ReEscalateEvery).
//
// The streak's *length* still comes from ordering alone. The ledger's
// inverted-timestamp keys already deliver records in order, and re-deriving that
// from the timestamps would only add a failure mode. So an unparseable StartedAt
// cannot corrupt a streak: it costs the time-based pacing and nothing else, and
// that pacing falls back to counting runs.
//
// UserID is which tenant's run this was, and is empty for every record written
// before per-tenant fan-out. Both decisions in this package key on
// (Command, UserID) rather than on Command alone, because under fan-out N
// tenants run the *same command string* and a command-only key silently
// inverts: see the Streak and Overdue docs. The empty value is a tenant like
// any other, so the whole pre-fan-out ledger keeps grading as the single tenant
// it describes.
type Record struct {
	ID        string `json:"id"`
	Command   string `json:"command"`
	UserID    string `json:"user_id,omitempty"`
	Status    string `json:"status"`
	StartedAt string `json:"started_at"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	LogTail   string `json:"log_tail,omitempty"`

	// Outcome mirrors lineupapi.Run.Outcome: the process's own statement about
	// an exit-0 run, for a reader — this package — that cannot join the
	// connection record lineupapi's HTTP surface joins at read time. See
	// OutcomeTenantActionable and the Streak doc.
	Outcome string `json:"outcome,omitempty"`
}

// OutcomeTenantActionable mirrors lineupapi.RunOutcomeTenantActionable (the
// duplication contract_test.go in internal/lineupapi guards, same as every
// other field on Record). It marks a SUCCESS ledger row — a connect that
// exited 0 on purpose so opsalert would not page the operator — that left the
// tenant needing to act. Streak treats it as evidence about nothing rather
// than as a recovery.
const OutcomeTenantActionable = "tenant_actionable"

// OutcomeOffSeason mirrors lineupapi.RunOutcomeOffSeason: an in-season-only
// job that exited 0 because the day fell outside the fantasy season. Unlike
// OutcomeTenantActionable it carries NO special handling here — it is an
// ordinary SUCCESS to Streak and an ordinary launch to Overdue — and that is
// the point: a winter of gated runs must read as a healthy schedule, and a
// job that stops launching in December must still page.
const OutcomeOffSeason = "off_season"

// Started parses StartedAt. The zero time means the record carries no usable
// timestamp, which every caller must treat as "unknown", never as "the epoch".
func (r Record) Started() time.Time {
	t, err := time.Parse(time.RFC3339, r.StartedAt)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// Kind is what, if anything, the operator should be told.
type Kind int

const (
	// None means stay quiet: a mid-streak repeat, or an ordinary success.
	None Kind = iota
	// Started is the first failure after a success — the outage begins.
	Started
	// Escalated is an outage worth another push. Two rules reach it, whichever
	// fires first: EscalateAt consecutive failures, or a streak a whole
	// ReEscalateEvery old that has crossed into a new window. On a cadence
	// slower than that window the second rule arrives first, so a daily
	// command's FIRST Escalated is its second failure, below EscalateAt.
	Escalated
	// Recovered is the first success after one or more failures.
	Recovered
)

func (k Kind) String() string {
	switch k {
	case Started:
		return "Started"
	case Escalated:
		return "Escalated"
	case Recovered:
		return "Recovered"
	default:
		return "None"
	}
}

// EscalateAt is the streak length that earns a second push on count alone.
// Three hourly runs is roughly two hours of the lineup hot path down — past
// any plausible transient.
//
// It is a *count*, which is why it cannot carry the whole job on its own: three
// runs is two hours for the hourly Lineup job and three days for any of the
// eleven daily commands. See ReEscalateEvery for the other half.
//
// So it is a ceiling on the first push rather than the trigger for it. Any
// cadence slower than ReEscalateEvery escalates before reaching this count: a
// daily command does so on its second failure. The wall clock has proven that
// outage already, where an hourly job needs three runs to prove it. Read this
// constant as "no slower than the third failure", and Streak's switch as two
// rules racing rather than one threshold.
const EscalateAt = 3

// ReEscalateEvery is how often an ongoing streak earns another push. The newest
// failure re-escalates when it falls in a later ReEscalateEvery window than the
// failure before it did, once the streak has been running for a whole window.
//
// The windows are absolute — fixed six-hour buckets on the wall clock, not an
// offset from the streak's own first failure — and that is load-bearing. See
// reEscalateWindow.
//
// Six hours, for three reasons.
//
// It is longer than every sub-daily cadence infra declares (hourly Lineup and
// football-offers, six-hourly football-trades), so a broken job cannot page
// faster than once a window however often it runs. The push rate is bounded by
// the clock rather than by the run rate, which is what makes repeating safe at
// all: one broken job costs at most four extra pushes a day whether it runs 24
// times or once.
//
// It is shorter than the daily and weekly cadences, where the opposite problem
// bites. A daily job needs three days to reach EscalateAt, so the count alone
// left the eleven daily commands of the 2026-12-01 outage on a single Started
// apiece for 44 hours. Under a six-hour window every run of a daily job opens a
// new one, so those commands page once per failure — one push per day of
// downtime, which is the floor rather than noise.
//
// And it matches the heartbeat rule's own cron(15 */6 * * ? *): six hours is
// already this system's "nobody has looked at this lately" interval, so an
// operator who sleeps through one push gets the next inside the same day.
//
// An ordinary flap is untouched, whatever the wall clock is doing. A streak
// that has been failing for less than one whole window never re-escalates at
// all, so five hourly failures inside four hours produce exactly what they
// produced before — one Started and one Escalated — even when they straddle a
// bucket boundary.
//
// The two bounds together: at most one push per bucket per (command, tenant),
// and never more than two windows of silence while the job keeps running. The
// second bound is the loose one, because the first repeat has to wait for both
// a whole window of outage AND the next boundary after it.
//
// One consequence is worth stating, because it looks like a defect and is not.
// Absolute buckets mean every command in a wide outage re-escalates at roughly
// the same moment, so eleven dead commands arrive as eleven pushes together
// rather than scattered through the hour. That is the blast radius made legible:
// a burst reads as "everything is down", where the same eleven pushes spread at
// random read as eleven unrelated problems.
const ReEscalateEvery = 6 * time.Hour

// minStreakSpan floors StreakHorizon when the cadence table is missing, or when
// it describes only fast jobs.
//
// The table reaches this package through the notifier's JOB_SCHEDULES
// environment variable, and a malformed one is logged and dropped rather than
// fatal (opsnotify's loadSchedules) precisely so that a typo in the heartbeat's
// configuration cannot take the failure path down with it. Deriving the
// streak's horizon from that same table hands part of that coupling back: with
// no table there is no largest cadence, (EscalateAt-1) x nothing is zero, and a
// zero-length window is total silence — the one failure mode this package must
// not have.
//
// A week, because eleven of the sixteen declared jobs are daily: it holds seven
// consecutive daily runs, which covers the six-failure streak the 2026-12-01
// outage actually produced. It is also, to the day, the history the count
// window it replaces claimed to give and did not.
const minStreakSpan = 7 * 24 * time.Hour

// StreakHorizon is how far back a caller must read the ledger for Streak's
// answer to be sound: EscalateAt consecutive runs of the slowest declared
// schedule, which is EscalateAt-1 of that schedule's cadence gaps.
//
// It is a duration rather than a count of records, like Horizon and for the
// same underlying reason — a count measures the fleet's traffic, not one
// command's history — but the question is not the heartbeat's and the
// arithmetic does not come from the same place, so the two are derived
// separately even while they agree on a number.
//
// The heartbeat needs proof of absence: one run older than the largest cadence
// plus slack, past which a missing record is evidence rather than a short
// lookback. Streak needs to reach the last SUCCESS behind a failure streak, and
// no finite horizon can promise that — an outage is as long as it is. So the
// bound is set by the most history any verdict can actually consume instead.
// The ladder tops out at EscalateAt: past it the repeats are paced by the wall
// clock (see ReEscalateEvery), not by the count, so a fourth, tenth or
// hundredth visible failure cannot change which message is sent. EscalateAt
// consecutive runs span EscalateAt-1 cadence gaps, and reading that far back
// makes every rung reachable for every declared schedule — the two weekly jobs
// included, whose third consecutive failure sits fourteen days behind the
// newest and was previously invisible.
//
// What this deliberately does NOT reach is the SUCCESS behind that third
// failure. One more gap would (three times the weekly 8-day MaxGap is 24 days)
// and it would clear Verdict.AtLeast for a weekly job's first escalation — but
// at the audited 68.2 runs/day that is ~1640 records, past the cap the Lambda
// can read inside its 60s ceiling (opsnotify/ledger.go's ledgerCap). A horizon
// the read cannot honour is the same defect as the count window this replaces:
// a bound whose justification stopped being true. AtLeast is the honest answer
// for everything past the horizon, and it stays.
func StreakHorizon(scheds []Schedule, now time.Time) time.Time {
	span := minStreakSpan
	for _, s := range scheds {
		if h := (EscalateAt - 1) * s.MaxGap(); h > span {
			span = h
		}
	}
	return now.Add(-span)
}

// Verdict is the decision for one (command, tenant). Failure is the record that
// triggered a Started or Escalated verdict, so the caller can quote its log
// tail; it is nil for None and Recovered.
//
// Elapsed is how long the streak has been failing: its first failure's start to
// its newest failure's start. It understates the outage by however long the job
// had been healthy before that first failure, and it is zero whenever the two
// timestamps cannot be read or the streak is one run long. It exists so a
// repeated Escalated says something new each time — an identical message every
// six hours is only marginally harder to ignore than silence.
//
// AtLeast marks a verdict whose Streak and Elapsed are LOWER BOUNDS, because
// recs held no success behind the streak at all. Without this flag the alert
// would report a five-day outage as two days and read as precise.
//
// It survives the move from a count-bounded to a time-bounded read
// (StreakHorizon), and has to. The read is still bounded — a horizon, and
// opsnotify's record cap behind it — so an outage longer than the horizon still
// fills the whole slice with failures and still has no visible start. The
// horizon is in fact sized to land exactly there for the slowest schedules: a
// weekly job's third consecutive failure is reachable, the success behind it is
// one cadence further back, and this flag is what says so. All the new bound
// changes is how often the flag is needed, which was the point — a daily
// command's six-failure streak is now reported as six rather than as "3+".
//
// A Recovered verdict carries it on the same terms, bounded at the OTHER end of
// the outage: the success that ended it is hist[0] and is why the verdict exists
// at all, but the success that began it can still sit past the horizon. A weekly
// job is precisely that shape — the horizon reaches its third consecutive
// failure and deliberately not the success behind it — so without the flag
// "recovered after 3 failures" names the slice's depth and reads as the outage's
// length.
//
// It is also set, correctly, for a job whose very first run failed — the streak
// is one, and one is all that can be proven.
type Verdict struct {
	Kind    Kind
	Command string
	UserID  string
	Streak  int
	Elapsed time.Duration
	AtLeast bool
	Failure *Record
}

// Streak decides what to say about the newest run of command for tenant userID,
// given recs in newest-first order (the run ledger's inverted-timestamp keys
// list that way natively).
//
// The history is keyed on (command, userID), not on command alone. Under
// per-tenant fan-out every tenant runs the same command string into the same
// ledger, so a command-only history interleaves them — and since a SUCCESS
// breaks the streak, a tenant failing *every* run grades as healthy on its
// neighbours' successes. That failure is silent by construction: the code
// compiles, runs, and reports green.
//
// userID is empty for every record written before fan-out, and empty is treated
// as an ordinary tenant value rather than a wildcard, so the existing ledger
// grades exactly as it did. During cutover a mixed ledger holds both, and the
// two histories stay separate in both directions.
//
// Only terminal records count. RUNNING is the start-of-run write that the
// end-of-run write later overwrites at the same key, so an in-flight sibling
// run must not be mistaken for a break in the streak.
//
// A SUCCESS record carrying OutcomeTenantActionable is a connect that exited 0
// on purpose (so this package would not page the operator) but left the
// tenant needing to act — see Record.Outcome. It is not evidence the
// operator-facing streak recovered, so when it is the NEWEST record for this
// (command, userID) the verdict is None: not a false Recovered, and not a
// silent skip either — Streak is recomputed fresh every time a run stops, so
// skipping the newest record would re-report whatever verdict the OLDER
// history already earned, once per subsequent tenant-fault run. Any older
// such record is dropped from hist entirely, so it neither breaks a failure
// streak (a false Recovered) nor extends one (it is not a failure).
//
// The whole decision is derived from the ledger, which is why there is no
// counter object to keep consistent and no cooldown marker to expire: streak
// transitions deduplicate themselves, and so does re-escalation. Which window a
// failure falls in is a function of that failure's own timestamp and the
// streak's first, so recomputing the same streak always returns the same
// verdict — the property the task path relies on, since it recomputes from
// scratch on every ECS stop event.
func Streak(recs []Record, command, userID string) Verdict {
	var hist []Record
	for _, r := range recs {
		if r.Command != command || r.UserID != userID {
			continue
		}
		if r.Status != StatusSuccess && r.Status != StatusFailed {
			continue
		}
		hist = append(hist, r)
	}
	none := Verdict{Command: command, UserID: userID}
	if len(hist) == 0 {
		return none
	}

	if hist[0].Status == StatusSuccess && hist[0].Outcome == OutcomeTenantActionable {
		return none
	}
	hist = dropTenantActionableSuccesses(hist)

	if hist[0].Status == StatusSuccess {
		n := leadingFailures(hist[1:])
		if n == 0 {
			return none
		}
		return Verdict{
			Kind:    Recovered,
			Command: command,
			UserID:  userID,
			Streak:  n,
			// Failures all the way to the end of the slice: the success that
			// ENDED the outage is hist[0] and in hand, but the one that BEGAN
			// it was never reached, so n is a lower bound exactly as it is
			// below. A weekly job is the case this is for — StreakHorizon
			// reaches its third consecutive failure and, by design, not the
			// success behind it.
			AtLeast: n == len(hist)-1,
		}
	}

	n := leadingFailures(hist)
	streak := hist[:n]
	v := Verdict{
		Command: command,
		UserID:  userID,
		Streak:  n,
		Elapsed: streakSpan(streak),
		AtLeast: n == len(hist), // nothing but failures in the whole slice
		Failure: &hist[0],
	}
	switch {
	case n == 1:
		v.Kind = Started
	case n == EscalateAt, reEscalates(streak):
		v.Kind = Escalated
	}
	return v
}

// reEscalates reports whether the newest failure in streak has carried the
// outage into a window the failure before it had not reached. That is what
// keeps a long outage on the push channel past its first escalation.
//
// On a cadence slower than ReEscalateEvery it also supplies that first
// escalation. A daily command crosses a window on its second failure, and so
// escalates below EscalateAt — which is the point, because three runs of a
// daily job is three days.
//
// streak is the leading run of FAILED records, newest first, so streak[0] is
// the failure being judged and the last element is the oldest one still
// visible. A one-failure streak has nothing to compare against and never
// re-escalates; that case is Started.
//
// Two conditions, and both are needed. The streak must have been failing for a
// whole ReEscalateEvery, or a two-failure flap that happened to straddle a
// bucket boundary would page twice. And the newest failure must sit in a later
// bucket than the one before it, which is what paces the repeats.
//
// With no usable clock the buckets are counted in runs instead: every
// EscalateAt'th failure opens the next one, which is the rule the first
// escalation already follows. That fallback is deliberate rather than
// defensive. Every production record carries a timestamp, because its storage
// key is derived from one — but silence is the single failure mode this
// package must not have, so a degraded ledger must not cost the repeat
// entirely.
func reEscalates(streak []Record) bool {
	if len(streak) < 2 {
		return false
	}
	newest, prev := streak[0].Started(), streak[1].Started()
	if newest.IsZero() || prev.IsZero() {
		return len(streak)%EscalateAt == 0
	}
	if streakSpan(streak) < ReEscalateEvery {
		return false
	}
	return reEscalateWindow(newest).After(reEscalateWindow(prev))
}

// reEscalateWindow is the absolute ReEscalateEvery bucket a failure falls in.
//
// Absolute — derived from the record's own timestamp alone — rather than
// measured from the streak's first failure, and that is the whole reason this
// function exists. opsnotify hands Streak a BOUNDED window of the ledger
// (StreakHorizon, and opsnotify/ledger.go's ledgerCap behind it), so during an
// outage longer than that window the oldest failure Streak can see slides
// forward by one run for every run that lands. A window measured from that
// record stops widening the moment the slice saturates, and a frozen window
// re-escalates either on every single run or never again. "Never again" is the
// defect this whole change exists to remove, reappearing just past the horizon
// — the same way a per-run marker key stops working once the run it names falls
// out of the lookback, which Missed.NeedsAlert documents one file over.
//
// Widening that window does not retire the argument, which is why this is
// written against saturation in general rather than against any one bound. The
// horizon moved from under three days to ~16; a long enough outage still
// reaches it, and a weekly job reaches it in three runs by design.
//
// A bucket cannot drift, because it is a function of one timestamp. Truncate
// rather than division: it needs no zero check, and it reads as what it is.
func reEscalateWindow(t time.Time) time.Time {
	return t.UTC().Truncate(ReEscalateEvery)
}

// streakSpan is how long streak has been failing: its oldest READABLE failure's
// start to its newest failure's start.
//
// A record with an unreadable started_at is skipped rather than treated as the
// epoch, which would report a streak as decades old. Zero when the streak is
// one run long, when nothing older than its newest record can be read, or when
// the two are out of order — a negative span would render as a nonsense
// duration in the alert.
//
// Under a saturated ledger window this UNDERSTATES the outage, and both callers
// are sound with that. The alert says "over 2d" for a five-day outage, which is
// wrong only in the direction of modesty. And the span gate in reEscalates can
// only ever be delayed by it, never defeated: a command slow enough for its
// streak to be truncated has runs far enough apart that the truncated span is
// itself several windows wide.
func streakSpan(streak []Record) time.Duration {
	newest := streak[0].Started()
	if newest.IsZero() {
		return 0
	}
	for i := len(streak) - 1; i >= 1; i-- {
		first := streak[i].Started()
		if first.IsZero() {
			continue
		}
		if !newest.After(first) {
			return 0
		}
		return newest.Sub(first)
	}
	return 0
}

// dropTenantActionableSuccesses removes every tenant-actionable SUCCESS record
// from hist. The caller has already handled hist[0] being one (Streak returns
// before calling this in that case), so this only ever removes older entries
// in practice — but it is written to filter the whole slice rather than
// hist[1:] so that invariant lives in one place, not two.
func dropTenantActionableSuccesses(hist []Record) []Record {
	out := make([]Record, 0, len(hist))
	for _, r := range hist {
		if r.Status == StatusSuccess && r.Outcome == OutcomeTenantActionable {
			continue
		}
		out = append(out, r)
	}
	return out
}

// leadingFailures counts consecutive FAILED records from the front of recs.
func leadingFailures(recs []Record) int {
	n := 0
	for _, r := range recs {
		if r.Status != StatusFailed {
			break
		}
		n++
	}
	return n
}
