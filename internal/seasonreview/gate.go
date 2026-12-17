package seasonreview

import (
	"fmt"
	"time"

	"github.com/nixon-commits/rosterbot/internal/backtest"
	"github.com/nixon-commits/rosterbot/internal/fantrax"
)

// Recency is section 3. It holds no result, because the replay needs a Fantrax
// session and takes minutes. The section gives the command.
type Recency struct{ From, Through time.Time }

// Gate is section 4: what the weekly games-started gate did.
type Gate struct {
	Missing string

	From, Through time.Time
	// Unread is how many snapshots are in the store but could not be read.
	Unread  int
	Summary backtest.GateSummary
	Supply  backtest.RotationSupply

	// The alerts come from the activity feed, which keeps its records. The
	// dedup markers hold the same facts but not the date of each one.
	AlertsMissing string
	FloorAlerts   []string // UTC days
	ILAlerts      []string
}

func buildGate(src Sources, f feed, from, through time.Time) Gate {
	g := Gate{From: from, Through: through}
	if f.missing != "" {
		g.AlertsMissing = f.missing
	}
	for _, n := range f.records {
		switch n.Title {
		case "GS Floor Risk":
			if inWindow(utcDay(n.CreatedAt), from, through) {
				g.FloorAlerts = append(g.FloorAlerts, utcDay(n.CreatedAt))
			}
		case "IL Start Alert":
			if inWindow(utcDay(n.CreatedAt), from, through) {
				g.ILAlerts = append(g.ILAlerts, utcDay(n.CreatedAt))
			}
		}
	}

	if src.Snapshots == nil {
		g.Missing = "no projection snapshot store is configured"
		return g
	}
	var dates []time.Time
	var days []fantrax.DayRoster
	for d := from; !d.After(through); d = d.AddDate(0, 0, 1) {
		dates = append(dates, d)
		days = append(days, fantrax.DayRoster{Date: d})
	}
	st := newSnapshotReader(src.Snapshots)
	g.Summary = backtest.SummarizeGSGate(st, src.SnapshotDir, dates)
	g.Unread = st.failed
	if g.Summary.DaysWithSnapshot == 0 {
		g.Missing = fmt.Sprintf("no usable projection snapshot in the %d days of the window (%d stale, %d could not be read)",
			g.Summary.Days, g.Summary.DaysStale, g.Unread)
		return g
	}
	// Only the rotation half of the roster shape is read. It comes from the
	// snapshots alone, so the days carry no players.
	g.Supply = backtest.SummarizeRosterShape(st, src.SnapshotDir, days, 0, 0).Rotation()
	return g
}
