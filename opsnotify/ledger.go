package main

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nixon-commits/rosterbot/internal/opsalert"
	"github.com/nixon-commits/rosterbot/internal/s3blob"
	"github.com/nixon-commits/rosterbot/internal/statestore/layout"
)

// ledgerCap bounds a time-bounded ledger read. The horizon the caller asks for
// is the real stopping condition; this is only a backstop against a ledger that
// has grown far denser than the cadence table those horizons come from implies,
// so one slow invocation cannot run out the 60s Lambda ceiling.
//
// The arithmetic, at the 68.2 runs/day the 2026-12-07 audit measured: the
// deepest horizon either caller asks for is twice the weekly 8-day MaxGap —
// ~16 days, so ~1090 records. 1500 leaves about a third again in headroom
// before the cap starts binding, and when it does bind it degrades back into
// exactly the count window this file used to have, whose shortfall
// opsalert.Verdict.AtLeast already reports as a lower bound rather than as a
// measurement.
//
// One constant for both reads rather than one each. The cap is a property of
// `since` rather than of the question being asked, both questions resolve to
// the same depth at today's cadences (opsalert.Horizon and
// opsalert.StreakHorizon agree on ~16 days for entirely different reasons), and
// two names for one number invite them to drift apart for no reason.
//
// "At today's cadences" is carrying weight in that sentence, and nothing in the
// compiler holds it up: the depth comes from opsalert.EscalateAt and from
// infra's maxGap table, in two other modules, and this constant is unexported.
// TestLedgerCap_CoversTheDeepestHorizonItsCallersAskFor holds it up instead,
// and fails when either one grows past the cap.
const ledgerCap = 1500

// fetchConcurrency is how many ledger objects are read at once. Both reads are
// bounded by time, so the fetch is sized by the horizon rather than by a fixed
// window: ~1090 objects at today's rate, one GetObject each. The 200-record
// window this replaced measured 2-4s read one at a time, which puts the
// horizon's depth at 10-20s of the 60s budget if it were read the same way.
// A timeout here is a *silently missed* alert, so the read is widened rather
// than left to grow into one.
const fetchConcurrency = 32

// ledgerReader reads run ledger records straight out of S3.
//
// It goes through internal/s3blob rather than internal/lineupapi/s3lineup —
// which already has this code — because s3lineup imports internal/lineupapi,
// and that transitively pulls internal/fantrax and chromedp into the Lambda.
// s3blob depends only on the AWS S3 SDK.
type ledgerReader struct{ blob *s3blob.Blob }

func newLedgerReader(ctx context.Context, bucket string) (*ledgerReader, error) {
	b, err := s3blob.New(ctx, bucket, layout.RunLedger.S3Prefix)
	if err != nil {
		return nil, err
	}
	return &ledgerReader{blob: b}, nil
}

// isLedgerRecord reports whether a key's basename is a run-ledger record.
//
// The shape comes from lineupapi.RunKey: fmt.Sprintf("%010d-%s", inv, id) plus
// ".json". The zero padding is what makes lexicographic order equal
// chronological order, and the id may itself contain hyphens
// ("local-20260617211937"), so only the FIRST segment is checked.
//
// Shape is the discriminator rather than key depth. The previous test — skip
// anything containing a slash — was written to stop sub-objects sharing the
// prefix from hiding the ledger block (rosterbot-432), and it did that job
// until the ledger itself moved under user=<uid>/, at which point it excluded
// every real record. Shape survives that move, and is strictly stronger: it
// also rejects a stray top-level object, which the depth test never did.
func isLedgerRecord(base string) bool {
	if !strings.HasSuffix(base, ".json") {
		return false
	}
	stamp, rest, ok := strings.Cut(strings.TrimSuffix(base, ".json"), "-")
	if !ok || stamp == "" || rest == "" {
		return false
	}
	for _, r := range stamp {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// basename returns the part of a key after the last slash.
func basename(key string) string {
	if i := strings.LastIndex(key, "/"); i >= 0 {
		return key[i+1:]
	}
	return key
}

// keys returns the newest ledger keys, newest first, at most limit of them.
//
// ORDERING IS ON THE BASENAME, NOT THE WHOLE KEY, and that is the whole
// difficulty. Ledger keys carry an inverted-timestamp prefix, so an ascending
// listing is reverse-chronological — but only WITHIN one partition. Since the
// tenant cutover the ledger is spread across runledger/user=<uid>/ partitions,
// and "user=" sorts after every digit, so ordering on the whole key would put
// every pre-migration flat record ahead of every tenant record no matter when
// they ran. The basename is the inverted timestamp for flat and tenant records
// alike, so sorting on it interleaves partitions correctly.
//
// The consequence is that the LISTING can no longer stop early: a newer record
// may live in a partition that sorts last, so every key has to be seen before
// the newest N are known. Only the listing pays this — the fetch, which is the
// expensive part at one GetObject per record, still stops at limit. At the
// measured 68.2 runs/day that is a handful of ListObjectsV2 calls, and
// the walk follows continuation tokens so a partition cannot be hidden behind a
// page boundary (rosterbot-432, which partitions make easier to hit: one page
// can now be filled entirely by one tenant).
func (l *ledgerReader) keys(ctx context.Context, limit int) ([]string, error) {
	var keys []string
	err := l.blob.Walk(ctx, "", func(o s3blob.Object) bool {
		if isLedgerRecord(basename(o.Key)) {
			keys = append(keys, o.Key)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(keys, func(i, j int) bool {
		bi, bj := basename(keys[i]), basename(keys[j])
		if bi != bj {
			return bi < bj
		}
		return keys[i] < keys[j] // stable across partitions on a basename collision
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys, nil
}

// fetch reads one chunk of keys concurrently, preserving the input order.
// Objects that fail to read or decode are dropped: one unreadable record must
// not cost the whole history, and every caller's judgement degrades gracefully
// with a shorter one.
func (l *ledgerReader) fetch(ctx context.Context, keys []string) []opsalert.Record {
	out := make([]*opsalert.Record, len(keys))
	var wg sync.WaitGroup
	sem := make(chan struct{}, fetchConcurrency)
	for i, k := range keys {
		wg.Add(1)
		go func(i int, k string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			data, found, err := l.blob.Get(ctx, k)
			if err != nil || !found {
				return
			}
			var r opsalert.Record
			if json.Unmarshal(data, &r) == nil {
				out[i] = &r
			}
		}(i, k)
	}
	wg.Wait()

	recs := make([]opsalert.Record, 0, len(keys))
	for _, r := range out {
		if r != nil {
			recs = append(recs, *r)
		}
	}
	return recs
}

// since returns every record started at or after cutoff, newest first.
//
// This is the Lambda's only ledger read, and it is bounded by *time* rather
// than by count on purpose. Both callers need that, for reasons that are worth
// keeping apart even though they size the same read.
//
// A fixed count is unsound for the question the heartbeat asks: the hourly
// Lineup job writes ~14 records a day, so a weekly job's perfectly healthy run
// sits ~180 records deep and a 200-record window would drop it on any busy week
// — reporting a live job as never having run. Reading back to a cutoff derived
// from the declared cadences makes the absence of a record proof of absence.
//
// It is unsound for the streak's question in the mirror image of that. A count
// window makes how much of its OWN history a command can see a function of how
// busy every other job was, so one command's failure streak is truncated by its
// neighbours' traffic: the same 200 records were under three days at the
// measured 68.2 runs/day, which cut a daily command's six-failure outage down
// to three. See opsalert.StreakHorizon for how far back that read has to go.
//
// Keys are time-ordered, so the walk stops at the first chunk that reaches past
// the cutoff rather than reading the whole ledger. A record whose started_at
// cannot be parsed is KEPT rather than dropped, and does not stop the walk:
// Streak counts by ordering rather than by timestamp, so an unreadable stamp
// must cost the alert's pacing and not its count.
func (l *ledgerReader) since(ctx context.Context, cutoff time.Time) ([]opsalert.Record, error) {
	keys, err := l.keys(ctx, ledgerCap)
	if err != nil {
		return nil, err
	}

	var recs []opsalert.Record
	for start := 0; start < len(keys); start += fetchConcurrency {
		end := min(start+fetchConcurrency, len(keys))
		chunk := l.fetch(ctx, keys[start:end])
		reached := false
		for _, r := range chunk {
			if t := r.Started(); !t.IsZero() && t.Before(cutoff) {
				reached = true
				continue
			}
			recs = append(recs, r)
		}
		if reached {
			break
		}
	}
	return recs, nil
}
