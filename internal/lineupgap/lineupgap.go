// Package lineupgap writes the durable Lineup Gap Store: how each day's
// applied lineup scored against the hindsight-optimal one, as NDJSON
// partitioned by date.
//
// This is the only metric on the dashboard denominated in points the league
// actually awards. Projection accuracy (internal/report) says how well a system
// ranks players; this says what that ranking cost or saved in the standings.
//
// There is deliberately NO system dimension. Exactly one lineup was applied
// each day, and the hindsight-optimal total does not depend on which projection
// system was consulted — so the partition key is dt= alone and the entity name
// lives in the storage prefix, exactly as in internal/teamvalue. The
// consequence worth remembering: this store cannot discriminate between
// projection systems. Rank skill answers "which system"; this answers "what is
// the whole pipeline costing us".
//
// Unlike the Team Value Store, this series IS backfillable: past-period roster
// snapshots are immutable and cached, so a missed day is recoverable with
// `grade --dates`.
package lineupgap

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/nixon-commits/rosterbot/internal/ndjsonstore"
)

// gapsFilename is the leaf object name in every partition.
const gapsFilename = "gaps.ndjson"

// NoMatchupFilename is the leaf object name of the marker for a day on which
// the team had no scoring matchup. It is the counterpart of
// analysis.SkipMarkerFilename: the Infra listers can see only the key, so the
// name is the whole signal. It is NOT gapsFilename, so Reader never decodes it.
const NoMatchupFilename = "no-matchup.json"

// NoMatchup records that a date has no gap row on purpose, because the lineup
// scored for nobody (a bye, or a round after an elimination). Without it, the
// Infra page cannot tell that day from one that the grade job missed
// (rosterbot-3wg5).
type NoMatchup struct {
	Dt        string    `json:"dt"`
	Reason    string    `json:"reason"`
	WrittenAt time.Time `json:"written_at"`
}

// Row is one day's lineup decision graded against hindsight.
//
// Gap is signed as actual - optimal, so it is zero at best and negative when
// points were left on the bench. That sign convention matches
// backtest.LineupDayResult.Gap, which is where these numbers come from.
type Row struct {
	Dt         string  `json:"dt"`
	ActualPts  float64 `json:"actual_pts"`
	OptimalPts float64 `json:"optimal_pts"`
	Gap        float64 `json:"gap"` // actual - optimal; negative = left on bench
	StartedN   int     `json:"started_n"`
	BenchedN   int     `json:"benched_n"` // scored but not started
}

// Efficiency is the share of the hindsight-optimal total actually captured.
// Zero when there was no optimal total to capture (e.g. an off day).
func (r Row) Efficiency() float64 {
	if r.OptimalPts == 0 {
		return 0
	}
	return r.ActualPts / r.OptimalPts
}

// Writer persists a day's gap rows to the store, or a marker that says the day
// has none.
type Writer interface {
	WriteGaps(date time.Time, rows []Row) error
	WriteNoMatchup(date time.Time, m NoMatchup) error
}

func objectKey(date time.Time) string {
	return fmt.Sprintf("dt=%s/%s", date.UTC().Format("2006-01-02"), gapsFilename)
}

// ObjectKey is the store-relative partition key (dt=YYYY-MM-DD/gaps.ndjson).
func ObjectKey(date time.Time) string { return objectKey(date) }

type writer struct{ store ndjsonstore.Store }

// NewWriter returns a Writer persisting rows to store, partitioned as
// dt=YYYY-MM-DD/gaps.ndjson.
func NewWriter(store ndjsonstore.Store) Writer { return writer{store: store} }

// NewFileWriter returns a Writer over a local directory root.
func NewFileWriter(root string) Writer { return NewWriter(ndjsonstore.NewFileStore(root)) }

func (w writer) WriteGaps(date time.Time, rows []Row) error {
	return ndjsonstore.Write(w.store, objectKey(date), rows)
}

// NoMatchupKey is the store-relative key of a date's no-matchup marker.
func NoMatchupKey(date time.Time) string {
	return fmt.Sprintf("dt=%s/%s", date.UTC().Format("2006-01-02"), NoMatchupFilename)
}

func (w writer) WriteNoMatchup(date time.Time, m NoMatchup) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return w.store.Put(NoMatchupKey(date), b)
}
