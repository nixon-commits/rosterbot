package lineupapi

import (
	"context"
	"fmt"
	"time"

	"github.com/nixon-commits/rosterbot/internal/analysis"
	"github.com/nixon-commits/rosterbot/internal/lineupgap"
	"github.com/nixon-commits/rosterbot/internal/statestore/layout"
)

// SeasonSource gives the inclusive first and last day of a year's baseball
// season. *schedule.Client implements it with a request to MLB statsapi.
//
// The Infra page asks MLB directly and does not read a file that a scheduled
// job writes. Such a file becomes old when the jobs stop, which is the failure
// that this page must show. MLB needs no credentials and no new IAM grant, and
// it is also the fallback of the season gate (cmd/season_gate.go). Each fantasy
// season is inside MLB's regular season, so a difference between the two can
// only make the page judge a few days too many.
type SeasonSource interface {
	SeasonDates(ctx context.Context, year int) (start, end time.Time, err error)
}

// seasonLookupTimeout bounds all season requests of one page load together.
// The API Lambda has 10s and the S3 listings need a part of it, so a source
// that does not answer must not use the rest.
const seasonLookupTimeout = 2 * time.Second

// InfraSeason is the season that the page used for its verdicts.
type InfraSeason struct {
	// Known is false when the source failed. Every row is then judged as if its
	// producer runs all year: rows can be stale or have gaps that nobody can
	// repair, but no real gap is hidden.
	Known bool `json:"known"`
	// InSeason is true from Start to End, inclusive.
	InSeason bool   `json:"in_season"`
	Start    string `json:"start,omitempty"`
	End      string `json:"end,omitempty"`
	Error    string `json:"error,omitempty"`
}

type seasonBounds struct {
	start, end time.Time // UTC midnight of the first and the last day
	err        error
}

// seasonCalendar answers season questions for one request. It asks the source
// at most once for each year. A nil calendar knows no season.
//
// "Unknown" is always the answer that keeps an alarm: an unknown season is not
// an off-season.
type seasonCalendar struct {
	ctx   context.Context
	src   SeasonSource
	years map[int]seasonBounds
	// spent is the time that the source used so far. The budget counts only the
	// source's own time, because the S3 listings run between two lookups.
	spent time.Duration
}

func (c *seasonCalendar) bounds(year int) (seasonBounds, bool) {
	if c == nil {
		return seasonBounds{}, false
	}
	b, ok := c.years[year]
	if !ok {
		b = c.fetch(year)
		if c.years == nil {
			c.years = map[int]seasonBounds{}
		}
		c.years[year] = b
	}
	return b, b.err == nil
}

func (c *seasonCalendar) fetch(year int) seasonBounds {
	left := seasonLookupTimeout - c.spent
	if left <= 0 {
		return seasonBounds{err: fmt.Errorf("season %d: not asked, the source used its %v", year, seasonLookupTimeout)}
	}
	ctx, cancel := context.WithTimeout(c.ctx, left)
	defer cancel()
	began := time.Now()
	start, end, err := c.src.SeasonDates(ctx, year)
	c.spent += time.Since(began)
	if err == nil && (start.Year() != year || end.Year() != year || end.Before(start)) {
		err = fmt.Errorf("season %d: unusable bounds %s to %s", year, start.Format(partitionLayout), end.Format(partitionLayout))
	}
	return seasonBounds{start: start, end: end, err: err}
}

// due is when the work of one day must be complete: the day itself, and then
// the artifact's normal tolerance. It applies at both ends of the season, so
// the job that grades the last day still has its morning, and no row is stale
// on opening day before its first run.
func due(day time.Time, a layout.Artifact) time.Time {
	return day.Add(layout.Day + a.MaxAge)
}

// offSeason reports whether the season is KNOWN to be over, or not started,
// for this artifact.
//
// Before the opener it needs the previous season too. The gap scan uses that
// season to show the days that were lost at its end. If the scan cannot do so,
// the stale row is the only sign of them, and it must stay.
func (c *seasonCalendar) offSeason(a layout.Artifact, now time.Time) bool {
	b, ok := c.bounds(now.Year())
	if !ok {
		return false
	}
	if now.Before(due(b.start, a)) {
		_, ok := c.bounds(now.Year() - 1)
		return ok
	}
	return !now.Before(due(b.end, a))
}

// judged returns the artifact with the MaxAge that applies now, and true if its
// age is not judged at all.
func (c *seasonCalendar) judged(a layout.Artifact, now time.Time) (layout.Artifact, bool) {
	switch {
	case a.Cadence == layout.InSeasonOnly && c.offSeason(a, now):
		a.MaxAge = 0
		return a, true
	case a.Cadence == layout.YearRound && a.OffSeasonMaxAge > 0 && c.offSeason(a, now):
		a.MaxAge = a.OffSeasonMaxAge
	}
	return a, false
}

// gaps is findGaps with the season applied. For an artifact that is written
// only in the season it changes two things.
//
// It drops each day that is known to be outside its year's season.
//
// It also scans to the end of the last season that is over, not only to the
// newest partition. A job that stopped before the season ended has no later
// partition, and in the winter its row is not stale, so nothing else on the
// page would show the days that it lost.
func (c *seasonCalendar) gaps(a layout.Artifact, partitions []string, now time.Time) []string {
	if c == nil || a.Cadence != layout.InSeasonOnly || len(partitions) == 0 {
		return findGaps(partitions, now)
	}
	newest := partitions[0]
	for _, d := range partitions {
		newest = max(newest, d)
	}
	through := newest
	for _, year := range []int{now.Year(), now.Year() - 1} {
		if b, ok := c.bounds(year); ok && !now.Before(due(b.end, a)) {
			through = max(newest, b.end.Format(partitionLayout))
			break
		}
	}
	var out []string
	for _, g := range findGapsThrough(partitions, through, now) {
		if c.inSeason(g) {
			out = append(out, g)
		}
	}
	return out
}

// inSeason is true for a day whose season is unknown.
func (c *seasonCalendar) inSeason(day string) bool {
	d, err := time.Parse(partitionLayout, day)
	if err != nil {
		return true
	}
	b, ok := c.bounds(d.Year())
	return !ok || (!d.Before(b.start) && !d.After(b.end))
}

// status describes the season of now for the response.
func (c *seasonCalendar) status(now time.Time) *InfraSeason {
	if c == nil {
		return nil
	}
	b, ok := c.bounds(now.Year())
	if !ok {
		return &InfraSeason{Error: b.err.Error()}
	}
	return &InfraSeason{
		Known:    true,
		InSeason: c.inSeason(now.Format(partitionLayout)),
		Start:    b.start.Format(partitionLayout),
		End:      b.end.Format(partitionLayout),
	}
}

// infraSeasons is the calendar for one GET /v1/infra.
func (cfg Config) infraSeasons(ctx context.Context) *seasonCalendar {
	if cfg.Seasons == nil {
		return nil
	}
	return &seasonCalendar{ctx: ctx, src: cfg.Seasons}
}

// IsSkipMarker reports whether an object with this base name is a marker that
// a producer writes for a day it skipped on purpose. Both listers use it, so
// that they cannot recognize different names.
func IsSkipMarker(base string) bool {
	return base == analysis.SkipMarkerFilename || base == lineupgap.NoMatchupFilename
}
