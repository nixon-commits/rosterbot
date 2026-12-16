// Package seasonreview builds the end-of-season review: six sections of
// numbers that the durable stores already hold, as one markdown document.
//
// The first review (docs/season-reviews/2026.md) was written by hand from a
// local copy of the bucket. This package makes the same numbers from the stores
// directly, so the next one starts from a command.
//
// Three rules hold for each section. It names its data window and its sample
// size. When its data is absent it says so, and it never prints a zero in that
// place. A failure in one section does not stop the others.
//
// The package only reads. Its sources are the read halves of the stores.
package seasonreview

import (
	"context"
	"sync"
	"time"

	"github.com/nixon-commits/rosterbot/internal/analysis"
	"github.com/nixon-commits/rosterbot/internal/backtest"
	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/lineupgap"
	"github.com/pmurley/go-fantrax/auth_client"
)

// League is the subset of *fantrax.Client that section 1 reads.
// fantrax.NewStoredClient supplies it with no login.
type League interface {
	GetSeasonDateRange() (time.Time, time.Time, error)
	GetScoringPeriodsAndTeams() ([]fantrax.ScoringPeriod, map[string]string, map[string]string, error)
	GetPlayoffBracket() (*auth_client.PlayoffBracket, error)
	GetActiveSlots() ([]fantrax.Slot, error)
	GetPitcherSlots() ([]fantrax.Slot, error)
	GetScoringWeights() (fantrax.ScoringWeights, error)
	GetPitcherScoringWeights() (fantrax.ScoringWeights, error)
	DailyFantasyPoints(teamID string, start, end, seasonStart time.Time, cacheDir string, cacheTTL time.Duration) ([]fantrax.DayRoster, error)
}

// Snapshots is the read half of backtest.SnapshotStore.
type Snapshots interface {
	Get(key string) ([]byte, bool, error)
}

// Runs is the list half of lineupapi.RunStore.
type Runs interface {
	List(ctx context.Context, limit int) ([]lineupapi.Run, error)
}

// Sources are the stores that the review reads. A nil source is an absent
// store, and the sections that need it say so.
type Sources struct {
	League        League
	Grades        analysis.Reader
	Gaps          lineupgap.Reader
	Snapshots     Snapshots
	SnapshotDir   string
	Runs          Runs
	Notifications lineupapi.NotificationStore
	// Lister counts the objects under a prefix of the deployed bucket. It is
	// nil for local stores.
	Lister lineupapi.InfraLister
	// RunsPrefix and FeedPrefix are the prefixes behind Runs and Notifications.
	// Their readers drop an object that they cannot read, with no error, so the
	// review counts the objects to find out how many records are absent.
	RunsPrefix, FeedPrefix string
}

// Options selects the season and its windows.
type Options struct {
	Season int
	TeamID string
	// Now is the time of the review. It decides which weeks are complete and
	// which ops-alert markers have expired.
	Now time.Time
	// Through is the last day that the review counts. Zero means the last day
	// of the season, or yesterday if the season is not finished.
	Through time.Time
	// CaptureSplit, when set, reports pitcher bias separately before and after
	// this day. Use it when the hour of the shadow capture changed in the
	// season, because the two halves then measure different things.
	CaptureSplit time.Time
	// GateFrom, when set, starts the window of section 4. Use it when the
	// games-started gate changed in the season and the earlier days do not
	// describe the gate as it is now.
	GateFrom time.Time
}

// Review is the complete set of numbers behind one document.
type Review struct {
	Season      int
	GeneratedAt time.Time
	// From and Through are the window of sections 2 to 6.
	From, Through time.Time
	// WindowNote says how the window was found when the season calendar was
	// not available. It is empty in the normal case.
	WindowNote string

	Efficiency  Efficiency
	Projections Projections
	Recency     Recency
	Gate        Gate
	Cadence     Cadence
	Operations  Operations
}

// Empty reports whether no section found data.
func (r Review) Empty() bool {
	return r.Efficiency.Missing != "" && r.Efficiency.MonthsMissing != "" && r.Projections.Missing != "" &&
		r.Gate.Missing != "" && r.Cadence.Missing != "" &&
		r.Operations.RunsMissing != "" && r.Operations.FeedMissing != ""
}

// Build reads the stores and computes each section.
func Build(ctx context.Context, src Sources, o Options) Review {
	today := dateOnly(o.Now)
	season := loadSeason(src.League, o.Season)

	r := Review{Season: o.Season, GeneratedAt: o.Now}
	r.From = time.Date(o.Season, 1, 1, 0, 0, 0, 0, time.UTC)
	r.Through = time.Date(o.Season, 12, 31, 0, 0, 0, 0, time.UTC)
	if season.err == nil {
		r.From, r.Through = season.start, season.end
	} else {
		r.WindowNote = "The season calendar is not available, so the window is the calendar year."
	}
	if !r.Through.Before(today) {
		r.Through = today.AddDate(0, 0, -1)
	}
	if !o.Through.IsZero() {
		r.Through = o.Through
	}

	// These four read thousands of objects between them, one at a time, and no
	// one of them needs the result of another.
	var feed feed
	var runs ledger
	var wg sync.WaitGroup
	wg.Go(func() { feed = loadFeed(ctx, src, r.From, r.Through) })
	wg.Go(func() { runs = loadRuns(ctx, src, r.From, r.Through) })
	wg.Go(func() { r.Efficiency = buildEfficiency(src, season, o.TeamID, r.From, r.Through) })
	wg.Go(func() { r.Projections = buildProjections(src.Grades, r.From, r.Through, o.CaptureSplit) })
	wg.Wait()

	r.Recency = Recency{From: r.From, Through: r.Through}
	gateFrom := r.From
	if !o.GateFrom.IsZero() {
		gateFrom = o.GateFrom
	}
	r.Gate = buildGate(src, feed, gateFrom, r.Through)
	r.Cadence = buildCadence(runs, feed, season, o.TeamID)
	r.Operations = buildOperations(ctx, src.Lister, runs, feed, r.From, r.Through, o.Now)
	return r
}

// readOnlySnapshots adapts Snapshots to backtest.SnapshotStore, whose readers
// take the full store. Put is refused, so the review cannot write a snapshot.
type readOnlySnapshots struct{ Snapshots }

func (readOnlySnapshots) Put(string, []byte) error { return errReadOnly }

var _ backtest.SnapshotStore = readOnlySnapshots{}

func dateOnly(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func day(t time.Time) string { return t.Format("2006-01-02") }

// inWindow compares calendar days as text. Each store stamps its records in
// UTC, so a day here is a UTC day.
func inWindow(dt string, from, through time.Time) bool {
	return dt >= day(from) && dt <= day(through)
}

// utcDay is the date part of an RFC 3339 UTC timestamp.
func utcDay(ts string) string {
	if len(ts) < 10 {
		return ""
	}
	return ts[:10]
}
