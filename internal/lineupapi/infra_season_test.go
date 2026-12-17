package lineupapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/analysis"
	"github.com/nixon-commits/rosterbot/internal/lineupgap"
	"github.com/nixon-commits/rosterbot/internal/statestore/layout"
)

// fakeSeasons has the real MLB bounds for 2026 and 2027.
type fakeSeasons struct {
	down  map[int]bool
	calls map[int]int
}

func (f *fakeSeasons) SeasonDates(_ context.Context, year int) (time.Time, time.Time, error) {
	if f.calls == nil {
		f.calls = map[int]int{}
	}
	f.calls[year]++
	if f.down[year] {
		return time.Time{}, time.Time{}, fmt.Errorf("mlb season %d: status 503", year)
	}
	switch year {
	case 2026:
		return ymd(2026, 3, 25), ymd(2026, 9, 27), nil
	case 2027:
		return ymd(2027, 3, 24), ymd(2027, 9, 26), nil
	}
	return time.Time{}, time.Time{}, errors.New("no such season")
}

func dayRange(from, to time.Time, except ...string) []string {
	skip := map[string]bool{}
	for _, d := range except {
		skip[d] = true
	}
	var out []string
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		if k := d.Format(partitionLayout); !skip[k] {
			out = append(out, k)
		}
	}
	return out
}

// seasonRow judges one artifact with a listing that one tenant owns.
func seasonRow(t *testing.T, src SeasonSource, a layout.Artifact, days []string, modified, now time.Time) ArtifactStatus {
	t.Helper()
	l := PrefixListing{Objects: len(days) + 1, LastModified: modified, Partitions: days}
	if a.PerTenant {
		l.Tenants = map[string]TenantListing{"u1": {Objects: len(days) + 1, LastModified: modified, Partitions: days}}
	}
	lister := &fakeInfraLister{byPrefix: map[string]PrefixListing{a.S3Prefix: l}}
	var cal *seasonCalendar
	if src != nil {
		cal = &seasonCalendar{ctx: context.Background(), src: src}
	}
	st := buildStatusIn(context.Background(), lister, []layout.Artifact{a}, now, tenantFilter{}, cal)
	return st.Artifacts[0]
}

var decemberNow = time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)

// Goal 1. Every artifact that is written only in the season is quiet in the
// winter, when its last write was the normal last write of the season.
func TestInfraSeason_InSeasonArtifactsAreQuietInTheWinter(t *testing.T) {
	n := 0
	for _, a := range layout.All() {
		if a.Cadence != layout.InSeasonOnly {
			continue
		}
		n++
		row := seasonRow(t, &fakeSeasons{}, a, dayRange(ymd(2026, 8, 1), ymd(2026, 9, 27)), ymd(2026, 9, 28), decemberNow)
		if row.Health != HealthOK || len(row.Gaps) != 0 {
			t.Errorf("%s: health %q gaps %v, want ok and none", a.Name, row.Health, row.Gaps)
		}
		if !row.OffSeason {
			t.Errorf("%s: OffSeason = false; the page must say why an old row is ok", a.Name)
		}
	}
	if n == 0 {
		t.Fatal("no in-season artifact; the test proves nothing")
	}
}

// A job that runs all winter has no excuse.
func TestInfraSeason_YearRoundArtifactsStayStaleInTheWinter(t *testing.T) {
	for _, a := range layout.All() {
		if a.Cadence != layout.YearRound || !a.Durable {
			continue
		}
		row := seasonRow(t, &fakeSeasons{}, a, nil, ymd(2026, 9, 28), decemberNow)
		if row.Health != HealthStale || row.OffSeason {
			t.Errorf("%s: health %q off_season %v, want stale and false", a.Name, row.Health, row.OffSeason)
		}
	}
}

// A December hole in a year-round series is data loss (production has six such
// days, 2026-12-02 to 12-07).
func TestInfraSeason_YearRoundGapInTheWinterStays(t *testing.T) {
	days := dayRange(ymd(2026, 11, 20), ymd(2026, 12, 15), "2026-12-02", "2026-12-03")
	row := seasonRow(t, &fakeSeasons{}, layout.TeamValues, days, decemberNow, decemberNow)
	if want := []string{"2026-12-02", "2026-12-03"}; !equalStrings(row.Gaps, want) || row.Health != HealthGap {
		t.Errorf("gaps %v health %q, want %v and gap", row.Gaps, row.Health, want)
	}
}

// Goal 3, the positive control: a day in the season that the job missed is a
// gap during the season, in the winter, and in the next season.
func TestInfraSeason_MissedSeasonDayIsStillAGap(t *testing.T) {
	const missed = "2026-08-21"
	want := []string{missed}
	season := dayRange(ymd(2026, 8, 1), ymd(2026, 9, 27), missed)
	for _, a := range []layout.Artifact{layout.Analysis, layout.LineupGaps} {
		for name, tc := range map[string]struct {
			days []string
			now  time.Time
		}{
			"in season":   {dayRange(ymd(2026, 8, 1), ymd(2026, 9, 1), missed), ymd(2026, 9, 2)},
			"winter":      {season, decemberNow},
			"next season": {append(append([]string{}, season...), dayRange(ymd(2027, 3, 24), ymd(2027, 4, 9))...), ymd(2027, 4, 10)},
		} {
			row := seasonRow(t, &fakeSeasons{}, a, tc.days, tc.now, tc.now)
			if !equalStrings(row.Gaps, want) {
				t.Errorf("%s, %s: gaps = %v, want %v", a.Name, name, row.Gaps, want)
			}
		}
	}
}

// A job that stopped BEFORE the season ended left no partition after its last
// one, and the plain scan ends there. In the season the stale row shows that
// fault. In the winter the row is not stale, so the scan must reach the end of
// the season, or the fault disappears from the page.
func TestInfraSeason_DaysLostAtTheEndOfTheSeasonAreGaps(t *testing.T) {
	want := dayRange(ymd(2026, 9, 14), ymd(2026, 9, 27))
	for name, now := range map[string]time.Time{
		"december":          decemberNow,
		"february":          ymd(2027, 2, 1),
		"start of the next": ymd(2027, 3, 25),
	} {
		row := seasonRow(t, &fakeSeasons{}, layout.LineupGaps, dayRange(ymd(2026, 8, 1), ymd(2026, 9, 13)), ymd(2026, 9, 16), now)
		if !equalStrings(row.Gaps, want) {
			t.Errorf("%s: gaps = %v, want the 14 days after the last write", name, row.Gaps)
		}
		if row.Health != HealthOK {
			t.Errorf("%s: health = %q, want ok", name, row.Health)
		}
	}
}

// Each job gets its normal tolerance at both ends of the season. The grade of
// the last day is written the morning after it.
func TestInfraSeason_BoundariesKeepTheTolerance(t *testing.T) {
	at := func(m time.Month, d, h, y int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.UTC) }
	before := dayRange(ymd(2026, 8, 1), ymd(2026, 9, 26))
	cases := []struct {
		name     string
		modified time.Time
		now      time.Time
		health   Health
		gaps     int
	}{
		{"last day not yet due", at(9, 27, 13, 2026), at(9, 28, 9, 2026), HealthOK, 0},
		{"dead job on the last day is stale", at(9, 20, 13, 2026), at(9, 27, 12, 2026), HealthStale, 0},
		{"last day missed", at(9, 27, 13, 2026), at(10, 1, 0, 2026), HealthOK, 1},
		{"opening day, nothing due yet", at(9, 28, 13, 2026), at(3, 24, 12, 2027), HealthOK, 1},
		{"opened and never ran", at(9, 28, 13, 2026), at(3, 28, 12, 2027), HealthStale, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := seasonRow(t, &fakeSeasons{}, layout.LineupGaps, before, tc.modified, tc.now)
			if row.Health != tc.health || len(row.Gaps) != tc.gaps {
				t.Errorf("health %q gaps %v, want %q and %d", row.Health, row.Gaps, tc.health, tc.gaps)
			}
		})
	}
}

// A source that fails must hide nothing. Each verdict is then the same as with
// no source, and the response says that the season is unknown.
func TestInfraSeason_UnknownSeasonJudgesEverything(t *testing.T) {
	src := &fakeSeasons{down: map[int]bool{2026: true, 2027: true}}
	days := dayRange(ymd(2026, 8, 1), ymd(2026, 9, 13), "2026-08-21")
	got := seasonRow(t, src, layout.Analysis, days, ymd(2026, 9, 16), decemberNow)
	plain := seasonRow(t, nil, layout.Analysis, days, ymd(2026, 9, 16), decemberNow)
	if got.Health != HealthStale || got.OffSeason || !equalStrings(got.Gaps, plain.Gaps) || len(got.Gaps) == 0 {
		t.Errorf("got health %q off_season %v gaps %v; want stale, false and %v", got.Health, got.OffSeason, got.Gaps, plain.Gaps)
	}

	// One year of the two is down. Before the opener, the verdict needs the
	// previous season also: without it, the lost end of that season would
	// vanish with the stale row.
	src = &fakeSeasons{down: map[int]bool{2026: true}}
	got = seasonRow(t, src, layout.LineupGaps, days, ymd(2026, 9, 16), ymd(2027, 2, 1))
	if got.Health != HealthStale {
		t.Errorf("previous season unknown: health %q, want stale", got.Health)
	}
	if src.calls[2026] != 1 {
		t.Errorf("asked for 2026 %d times in one page load, want 1", src.calls[2026])
	}
}

// A source that does not answer must not use the Lambda's time.
func TestInfraSeason_SlowSourceIsBounded(t *testing.T) {
	src := seasonFunc(func(ctx context.Context, _ int) (time.Time, time.Time, error) {
		<-ctx.Done()
		return time.Time{}, time.Time{}, ctx.Err()
	})
	cfg := Config{Token: "t", Infra: &fakeInfraLister{}, Seasons: src}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/infra", nil)
	r.Header.Set("Authorization", "Bearer t")
	w := httptest.NewRecorder()
	start := time.Now()
	Handler(cfg).ServeHTTP(w, r)
	if el := time.Since(start); el > seasonLookupTimeout+time.Second {
		t.Errorf("page took %v", el)
	}
	if w.Code != http.StatusOK {
		t.Errorf("status %d, want 200", w.Code)
	}
}

type seasonFunc func(context.Context, int) (time.Time, time.Time, error)

func (f seasonFunc) SeasonDates(ctx context.Context, y int) (time.Time, time.Time, error) {
	return f(ctx, y)
}

func TestInfraSeason_ResponseNamesTheSeason(t *testing.T) {
	cal := func(s SeasonSource) *seasonCalendar { return &seasonCalendar{ctx: context.Background(), src: s} }
	build := func(c *seasonCalendar, now time.Time) *InfraSeason {
		return buildStatusIn(context.Background(), &fakeInfraLister{}, nil, now, tenantFilter{}, c).Season
	}
	if got := build(nil, decemberNow); got != nil {
		t.Errorf("no source: season = %+v, want nil", got)
	}
	got := build(cal(&fakeSeasons{}), decemberNow)
	if got == nil || !got.Known || got.InSeason || got.Start != "2026-03-25" || got.End != "2026-09-27" {
		t.Errorf("december: season = %+v", got)
	}
	if got := build(cal(&fakeSeasons{}), time.Date(2026, 9, 27, 23, 0, 0, 0, time.UTC)); got == nil || !got.InSeason {
		t.Errorf("last day: season = %+v, want in season", got)
	}
	got = build(cal(&fakeSeasons{down: map[int]bool{2026: true}}), decemberNow)
	if got == nil || got.Known || got.Error == "" {
		t.Errorf("source down: season = %+v, want unknown with an error", got)
	}
}

// In the winter Claims writes run output once a day, so 6h is the wrong limit
// and a missed day is still a fault.
func TestInfraSeason_RunOutputHasAWinterTolerance(t *testing.T) {
	for age, want := range map[time.Duration]Health{9 * time.Hour: HealthOK, 30 * time.Hour: HealthStale} {
		if row := seasonRow(t, &fakeSeasons{}, layout.RunOutput, nil, decemberNow.Add(-age), decemberNow); row.Health != want {
			t.Errorf("winter, %v old: %q, want %q", age, row.Health, want)
		}
	}
	now := ymd(2026, 7, 10)
	if row := seasonRow(t, &fakeSeasons{}, layout.RunOutput, nil, now.Add(-9*time.Hour), now); row.Health != HealthStale {
		t.Errorf("in season, 9h old: %q, want stale", row.Health)
	}
}

// Goal 2, with the real writers and the real local lister: a marked day is
// skipped, and an unmarked day beside it is a gap.
func TestInfraSeason_NoMatchupDayIsSkippedNotMissing(t *testing.T) {
	root := t.TempDir()
	w := lineupgap.NewFileWriter(filepath.Join(root, layout.LineupGaps.LocalDir))
	for d := ymd(2026, 9, 10); !d.After(ymd(2026, 9, 27)); d = d.AddDate(0, 0, 1) {
		var err error
		switch {
		case d.Equal(ymd(2026, 9, 11)): // the job missed this day
		case d.After(ymd(2026, 9, 13)):
			err = w.WriteNoMatchup(d, lineupgap.NoMatchup{Reason: "eliminated"})
		default:
			err = w.WriteGaps(d, []lineupgap.Row{{ActualPts: 1}})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	cal := &seasonCalendar{ctx: t.Context(), src: &fakeSeasons{}}
	row := buildStatusIn(t.Context(), NewFileInfraStore(root), []layout.Artifact{layout.LineupGaps}, decemberNow, tenantFilter{}, cal).Artifacts[0]
	if want := []string{"2026-09-11"}; !equalStrings(row.Gaps, want) {
		t.Errorf("gaps = %v, want %v", row.Gaps, want)
	}
	if want := dayRange(ymd(2026, 9, 14), ymd(2026, 9, 27)); !equalStrings(row.Skipped, want) {
		t.Errorf("skipped = %v, want %v", row.Skipped, want)
	}
}

func TestIsSkipMarker(t *testing.T) {
	for base, want := range map[string]bool{
		analysis.SkipMarkerFilename: true, lineupgap.NoMatchupFilename: true,
		"gaps.ndjson": false, "grades.ndjson": false, "": false,
	} {
		if got := IsSkipMarker(base); got != want {
			t.Errorf("IsSkipMarker(%q) = %v, want %v", base, got, want)
		}
	}
}
