package seasonreview

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/statestore/layout"
)

// Operations is section 6: what ran, what failed and what was sent.
type Operations struct {
	From, Through time.Time

	RunsMissing   string
	RunsTruncated bool
	UnreadRuns    int // see Cadence
	FirstRun      string
	LastRun       string
	Runs          int
	Failed        int
	Unfinished    int // rows that still say RUNNING
	OffSeason     int
	FailedByMonth []Count
	FailedByJob   []Count

	FeedMissing   string
	FeedTruncated bool
	UnreadFeed    int
	Notifications int
	ByKind        []Count
	StaleCache    int

	MarkersMissing string
	MarkersFrom    time.Time // the oldest day that a marker can describe
	Markers        []Count
}

// Count is a labeled total.
type Count struct {
	Label string
	N     int
}

// markerLife is how long the bucket keeps an ops-alert marker: the CDK expires
// opsalert/ after 30 days.
const markerLife = 30 * 24 * time.Hour

// markerKinds are the first path segments of the ops-alert marker keys. The
// keys are built by opsalert's MarkerKey methods and by opsnotify.
var markerKinds = []struct{ label, prefix string }{
	{"task failure", "task/"},
	{"CloudWatch alarm", "alarm/"},
	{"overdue heartbeat", "heartbeat/"},
	{"build drift", "builddrift"},
}

func buildOperations(ctx context.Context, markers lineupapi.InfraLister, l ledger, f feed, from, through, now time.Time) Operations {
	o := Operations{
		From: from, Through: through,
		RunsMissing: l.missing, RunsTruncated: l.truncated, UnreadRuns: l.unread,
		FeedMissing: f.missing, FeedTruncated: f.truncated, UnreadFeed: f.unread,
	}

	byMonth, byJob := map[string]int{}, map[string]int{}
	for _, r := range l.records {
		d := utcDay(r.StartedAt)
		if o.FirstRun == "" || d < o.FirstRun {
			o.FirstRun = d
		}
		if d > o.LastRun {
			o.LastRun = d
		}
		o.Runs++
		if r.Outcome == outcomeOffSeason {
			o.OffSeason++
		}
		switch r.Status {
		case "FAILED":
			o.Failed++
			byMonth[d[:7]]++
			job, _, _ := strings.Cut(r.Command, " ")
			byJob[job]++
		case "RUNNING":
			o.Unfinished++
		}
	}
	for _, m := range sortedKeys(byMonth) {
		o.FailedByMonth = append(o.FailedByMonth, Count{m, byMonth[m]})
	}
	o.FailedByJob = largestFirst(byJob)

	byKind := map[string]int{}
	for _, n := range f.records {
		o.Notifications++
		byKind[n.Kind]++
		if strings.Contains(n.Title, "Stale cache") {
			o.StaleCache++
		}
	}
	o.ByKind = largestFirst(byKind)

	o.Markers, o.MarkersFrom, o.MarkersMissing = countMarkers(ctx, markers, through, now)
	return o
}

// countMarkers counts the ops-alert markers that are still in the bucket. They
// are not a season total: a marker lives for 30 days. If the window ended
// before that, no marker in the bucket is about the season, and a count would
// be wrong rather than small.
func countMarkers(ctx context.Context, lister lineupapi.InfraLister, through, now time.Time) ([]Count, time.Time, string) {
	if lister == nil {
		return nil, time.Time{}, "the markers are in the deployed bucket only"
	}
	oldest := dateOnly(now.Add(-markerLife))
	if through.Before(oldest) {
		return nil, oldest, fmt.Sprintf(
			"a marker expires after 30 days, so the bucket has none from before %s and the window ended on %s",
			day(oldest), day(through))
	}
	var out []Count
	for _, k := range markerKinds {
		got, err := lister.ListPrefix(ctx, layout.OpsAlertMarkers.S3Prefix+k.prefix)
		if err != nil {
			return nil, oldest, fmt.Sprintf("the markers could not be listed: %v", err)
		}
		if got.Truncated {
			return nil, oldest, "the list of markers is incomplete"
		}
		out = append(out, Count{k.label, got.Objects})
	}
	return out, oldest, ""
}

func largestFirst(m map[string]int) []Count {
	out := make([]Count, 0, len(m))
	for k, n := range m {
		out = append(out, Count{k, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Label < out[j].Label
	})
	return out
}
