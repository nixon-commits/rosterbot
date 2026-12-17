package seasonreview

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nixon-commits/rosterbot/internal/backtest"
	"github.com/nixon-commits/rosterbot/internal/recap"
)

// doc is a small markdown writer. Render collects the document in memory, so a
// failed write to the destination never leaves half a section.
type doc struct{ b strings.Builder }

func (d *doc) p(format string, args ...any) { fmt.Fprintf(&d.b, format+"\n\n", args...) }

func (d *doc) table(head []string, rows [][]string) {
	d.b.WriteString("| " + strings.Join(head, " | ") + " |\n")
	d.b.WriteString("|" + strings.Repeat("---|", len(head)) + "\n")
	for _, r := range rows {
		d.b.WriteString("| " + strings.Join(r, " | ") + " |\n")
	}
	d.b.WriteString("\n")
}

// absent is the one form in which a section says that it has no data.
func (d *doc) absent(what, why string) { d.p("**%s: no data.** Reason: %s.", what, why) }

// loss says that a count can be low because the store did not give each record.
func (d *doc) loss(l loss, what string) {
	if l.Unread > 0 {
		d.p("**%d stored %s record(s) could not be read**, so the counts can be low. Run the command again.", l.Unread, what)
	}
	if l.Unknown != "" {
		d.p("**The check for lost %s records is not complete:** %s. The counts can be low.", what, l.Unknown)
	}
}

// firstOf joins the first five items and gives the number of the others.
func firstOf(items []string) string {
	const show = 5
	if len(items) <= show {
		return strings.Join(items, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(items[:show], "; "), len(items)-show)
}

func (d *doc) decision() { d.p("**Decision:** (to write)") }

// Render writes the review as markdown.
func Render(w io.Writer, r Review) error {
	d := &doc{}
	d.p("# %d season review", r.Season)
	d.p("**Status:** numbers only. `rosterbot season-review` wrote this file on %s from the stores. "+
		"The text and the decisions are still to write.", day(r.GeneratedAt))
	d.p("**Window:** %s to %s for sections 2 to 6, unless a section states a different one. A day is a UTC day, "+
		"so the evening runs of a game day count for the next day.",
		day(r.From), day(r.Through))
	if r.WindowNote != "" {
		d.p("%s", r.WindowNote)
	}
	d.efficiency(r.Efficiency)
	d.projections(r.Projections)
	d.recency(r.Recency)
	d.gate(r.Gate)
	d.cadence(r.Cadence)
	d.operations(r.Operations)
	_, err := io.WriteString(w, strings.TrimRight(d.b.String(), "\n")+"\n")
	return err
}

func (d *doc) efficiency(e Efficiency) {
	d.p("## 1. Did the bot beat the league at lineup setting?")
	if e.Missing != "" {
		d.absent("League efficiency", e.Missing)
	} else {
		d.p("**Window:** %d regular-season weeks, %s to %s. **Sample:** %d of %d team-weeks, %d teams. "+
			"**Source:** the stored Fantrax roster snapshots, graded by the hindsight optimizer of the recap site. "+
			"Efficiency is actual points divided by the points of the hindsight-optimal lineup, pooled over the weeks.",
			e.Weeks, day(e.Start), day(e.End), e.TeamWeeks, e.Expected, len(e.Regular))
		d.p("The win-loss record is not shown. The stores do not hold the regular-season pairings.")
		d.table([]string{"Rank", "Team", "Weeks", "Efficiency", "Actual", "Optimal"}, efficiencyRows(e.Regular, e.TeamID))
		d.p("League pooled efficiency is %s. The median team is at %s.", pct(e.Pooled), pct(e.Median))
		if len(e.Errors) > 0 {
			d.p("**%d team-week(s) were not read**, so the totals are low: %s.", len(e.Errors), firstOf(e.Errors))
		}
		if len(e.NoPoints) > 0 {
			d.p("**%d player-day(s) count as zero points**, because no MLB game log could be read for them, so the totals can be wrong: %s. "+
				"Run the command again. If a name stays in this list, MLB does not know the player by that name.", len(e.NoPoints), firstOf(e.NoPoints))
		}
		if len(e.Rounds) == 0 {
			d.p("**Playoffs:** no decided round in the window.")
		} else {
			d.p("**Playoffs:** %d decided pairing(s).", len(e.Rounds))
			rows := make([][]string, 0, len(e.Rounds))
			for _, x := range e.Rounds {
				rows = append(rows, []string{
					fmt.Sprintf("%d (%s to %s)", x.Round, day(x.Start), day(x.End)),
					fmt.Sprintf("%s %s, %s %s", cell(x.Winner.TeamName), num(x.Winner.ActualPts), cell(x.Loser.TeamName), num(x.Loser.ActualPts)),
					roundEfficiency(x.Winner, x.WinnerUnread), roundEfficiency(x.Loser, x.LoserUnread),
				})
			}
			d.table([]string{"Round", "Result", "Winner efficiency", "Loser efficiency"}, rows)
			d.p("Regular season and playoffs together, for the teams that played a round. " +
				"A bye or an eliminated week counts for nothing.")
			d.table([]string{"Rank", "Team", "Weeks", "Efficiency", "Actual", "Optimal"}, efficiencyRows(e.Full, e.TeamID))
		}
	}
	if e.MonthsMissing != "" {
		d.absent("Trend by month", e.MonthsMissing)
	} else {
		rows := make([][]string, 0, len(e.Months))
		for _, m := range e.Months {
			rows = append(rows, []string{m.Month, strconv.Itoa(m.Days), pct(m.Efficiency)})
		}
		d.p("Trend of the bot's team, from the Lineup Gap Store:")
		d.table([]string{"Month", "Graded days", "Efficiency"}, rows)
	}
	d.decision()
}

func roundEfficiency(tw recap.TeamWeek, unread bool) string {
	if unread {
		return "not read"
	}
	return pct(tw.Efficiency)
}

func efficiencyRows(lines []recap.EfficiencyLine, teamID string) [][]string {
	rows := make([][]string, 0, len(lines))
	for _, l := range lines {
		name := cell(l.TeamName)
		if l.TeamID == teamID {
			name = "**" + name + " (rosterbot)**"
		}
		rows = append(rows, []string{strconv.Itoa(l.Rank), name, strconv.Itoa(l.Weeks), pct(l.Efficiency), num(l.Actual), num(l.Optimal)})
	}
	return rows
}

func (d *doc) projections(p Projections) {
	d.p("## 2. Which projection system ranked players best?")
	if p.Missing != "" {
		d.absent("Rank skill", p.Missing)
		d.decision()
		return
	}
	d.p("**Window:** graded days from %s to %s. **Sample:** the days and player-days in the table. "+
		"**Source:** the Analysis Store. ρ is the Spearman correlation between projected and actual points on one day, "+
		"averaged over the days. A day with fewer than three players, or with equal points for all of them, has no ρ. Bias is projected minus actual, in points per game.", p.First, p.Last)
	split := !p.Split.IsZero()
	pitcherHead := "Pitcher bias"
	if split {
		pitcherHead = fmt.Sprintf("Pitcher bias (before / from %s)", day(p.Split))
	}
	head := []string{"System", "Graded days", "Player-days", "Mean daily ρ (days)", "Hitter ρ (days)", "Pitcher ρ (days)", "MAE", "Hitter bias", pitcherHead}
	rows := func(ss []SystemSkill) [][]string {
		var out [][]string
		for _, s := range ss {
			bias := signed(s.PitcherBias)
			if split {
				bias = signed(s.PitcherBefore) + " / " + signed(s.PitcherAfter)
			}
			out = append(out, []string{s.System, strconv.Itoa(s.Graded), num(float64(s.PlayerDays)),
				rhoDays(Mean{V: s.Rho, N: s.Days}), rhoDays(s.HitterRho), rhoDays(s.PitcherRho),
				fmt.Sprintf("%.2f", s.MAE), signed(s.HitterBias), bias})
		}
		return out
	}
	d.table(head, rows(p.Systems))
	d.p("The mean daily ρ ranks hitters and pitchers in one list. The optimizer ranks each role alone, " +
		"so read the two role columns before a decision.")
	if len(p.Withheld) > 0 {
		d.p("Some captures in the window used stale input, and the dashboard withholds them " +
			"(`analysis.Exclusions`). The table above includes them. Without them:")
		d.table(head, rows(p.Withheld))
	}
	if len(p.Pairs) == 0 {
		d.absent("Paired comparison", "no two systems were graded on the same day")
	} else {
		d.p("Paired by day, so each comparison is on the same slates. SE is the standard error of the mean difference.")
		d.pairs(p.Pairs)
		if len(p.WithheldPairs) > 0 {
			d.p("This table includes the withheld captures too. Without them:")
			d.pairs(p.WithheldPairs)
		}
	}
	d.decision()
}

func (d *doc) pairs(pairs []PairedSkill) {
	var out [][]string
	for _, x := range pairs {
		se := "n/a"
		if x.Days > 1 && x.SD > 0 {
			se = fmt.Sprintf("%.1f", x.MeanDelta/(x.SD/math.Sqrt(float64(x.Days))))
		}
		out = append(out, []string{x.A + " vs " + x.B, strconv.Itoa(x.Days),
			fmt.Sprintf("%+.3f (sd %.3f)", x.MeanDelta, x.SD), se,
			fmt.Sprintf("%d of %d (%.0f%%)", x.ABetter, x.Days, 100*float64(x.ABetter)/float64(x.Days))})
	}
	d.table([]string{"Comparison", "Days", "Mean Δρ", "Mean ÷ SE", "First is better on"}, out)
}

func (d *doc) recency(r Recency) {
	d.p("## 3. Does a recency blend help?")
	d.p("This command does not run the replay. The replay needs a Fantrax session, and it grades each strategy on each day. "+
		"**Window to use:** %s to %s. **Sample:** the replay prints its day count.", day(r.From), day(r.Through))
	d.p("```bash\ngo run . backtest --recency-experiment --dates %s:%s\n```", day(r.From), day(r.Through))
	d.p("Record the realized points and the mean daily gap of each strategy. Record the base system too: " +
		"the replay blends on the system in `experimentSystem` (`cmd/backtest.go`), " +
		"which can differ from the production system.")
	d.decision()
}

func (d *doc) gate(g Gate) {
	d.p("## 4. Did the games-started gate help or hurt?")
	if g.Missing != "" {
		d.absent("Gate decisions", g.Missing)
	} else {
		s := g.Summary
		d.p("**Window:** %s to %s. **Sample:** %d of %d days have a usable projection snapshot, and %d more are stale. "+
			"**Source:** the projection snapshots.", day(g.From), day(g.Through), s.DaysWithSnapshot, s.Days, s.DaysStale)
		if g.Unread > 0 {
			d.p("**%d snapshot(s) could not be read**, so the counts are low. Run the command again.", g.Unread)
		}
		d.p("- Starts suppressed by the gate: **%d** (%.1f projected points, gross).\n"+
			"- Starts protected by the weekly minimum: **%d** (%.1f projected points, gross).\n"+
			"- Probable-starter days on the roster: %d, which is %.1f for each seven days.\n"+
			"- %s\n- %s",
			s.SuppressedStarts, s.SuppressedPts, s.ProtectedStarts, s.ProtectedPts,
			s.StarterDays, float64(s.StarterDays)*7/float64(s.DaysWithSnapshot),
			floorLine(s), supplyLine(g.Supply))
	}
	if g.AlertsMissing != "" {
		d.absent("Alerts", g.AlertsMissing)
	} else {
		d.p("Alerts in the activity feed, %s to %s:\n\n- Weekly minimum at risk: %s.\n- Announced starter on the injured list: %s.",
			day(g.From), day(g.Through), occurrences(g.FloorAlerts), occurrences(g.ILAlerts))
	}
	d.decision()
}

func floorLine(s backtest.GateSummary) string {
	if s.FloorDays == 0 {
		return "Weekly minimum: no snapshot recorded one."
	}
	return fmt.Sprintf("Weekly minimum: %s, recorded on %d days.", span(s.FloorMin, s.FloorMax), s.FloorDays)
}

func supplyLine(r backtest.RotationSupply) string {
	supply, ok := r.SupplyPerWeek()
	if !ok {
		return "Rotation supply: no snapshot recorded a roster status."
	}
	line := fmt.Sprintf("Rotation supply: %.1f starts a week over %d days", supply, r.DaysWithSnapshot)
	if rate, ok := r.SupplyRate(); ok {
		return fmt.Sprintf("%s, which is %.0f%% of the largest recorded cap (%d).", line, 100*rate, r.GSCap)
	}
	return line + ", " + backtest.NoGSCapRecorded + "."
}

func (d *doc) cadence(c Cadence) {
	d.p("## 5. Is the hourly cadence worth it?")
	if c.Missing != "" {
		d.absent("Cadence", c.Missing)
		d.decision()
		return
	}
	var runs, days int
	for _, r := range c.Regimes {
		runs += r.Runs
		days += r.Days
	}
	d.p("**Window:** %s to %s. **Sample:** %s scheduled lineup runs on %d days with a matchup. %d day(s) with no matchup are left out. "+
		"**Source:** the run ledger for runs, the activity feed for pushes.",
		c.Regimes[0].First, c.Regimes[len(c.Regimes)-1].Last, num(float64(runs)), days, c.IdleDays)
	if c.EveningRuns > 0 {
		d.p("%d of the runs left out started on the evening of the last matchup day, after 00:00 UTC.", c.EveningRuns)
	}
	d.loss(c.RunLoss, "run")
	d.loss(c.FeedLoss, "notification")
	if c.CalendarNote != "" {
		d.p("%s", c.CalendarNote)
	}
	feed := c.FeedMissing == ""
	var rows [][]string
	for _, r := range c.Regimes {
		name := "today only"
		if r.Matchup {
			name = "hourly `--matchup`"
		}
		row := []string{fmt.Sprintf("%s (%s to %s)", name, r.First, r.Last), strconv.Itoa(r.Days),
			fmt.Sprintf("%.1f", float64(r.Runs)/float64(r.Days)), "no data", "no data", "no data"}
		if feed {
			row[3] = fmt.Sprintf("%.1f", float64(r.Pushes)/float64(r.Days))
			// Not 1 - pushes/runs: a --matchup run sends one push for each day
			// that it changed, and the daily one is not in Runs.
			row[4] = pct0(1 - float64(r.RunsPushed)/float64(r.Runs))
			if r.Moves > 0 {
				row[5] = fmt.Sprintf("%s of %s moves", pct0(float64(r.Repeats)/float64(r.Moves)), num(float64(r.Moves)))
			} else {
				row[5] = "no move"
			}
		}
		rows = append(rows, row)
	}
	d.table([]string{"Regime", "Days", "Hourly runs / day", "Lineup pushes / day", "No-op share (runs with no push)", "Same-day repeat moves"}, rows)
	if !feed {
		d.absent("Pushes", c.FeedMissing)
		d.decision()
		return
	}
	d.p("A run with no push is not always a run with no change. Since 2026-11-18 (rosterbot-jyt0.5) the bot applies a change " +
		"under the push threshold and does not send it. After that day, each no-op share is an upper limit.")
	d.gains("the complete window", c.Gains)
	d.gains("the 30 days to the last push", c.Last30)
	if c.PushesN > 0 {
		d.p("%d of %s lineup records have no gain in the text. They are failure records.", c.NoGain, num(float64(c.PushesN)))
	}
	d.decision()
}

func (d *doc) gains(what string, g *Gains) {
	if g == nil {
		d.absent("Push gains, "+what, "no push in the window reported a gain")
		return
	}
	share := func(n int) string { return pct0(float64(n) / float64(g.N)) }
	head := []string{"Gain in points"}
	row := []string{"Share of pushes"}
	for _, b := range g.Buckets {
		head = append(head, b.Label)
		row = append(row, share(b.N))
	}
	d.p("Push gains, %s: **%s pushes**, %s to %s. Median %.1f points, smallest %+.2f.", what, num(float64(g.N)), g.First, g.Last, g.Median, g.Min)
	d.table(head, [][]string{row})
	d.p("Of these pushes, %s came in the hour of the first run (14:00 UTC) and %s from 00:00 to 03:59 UTC.", share(g.FirstRun), share(g.Evening))
}

func (d *doc) operations(o Operations) {
	d.p("## 6. What did it cost to run?")
	d.p("**Window:** %s to %s. **Source:** the run ledger and the activity feed of one user, the user that this command ran for.", day(o.From), day(o.Through))
	if o.RunsMissing != "" {
		d.absent("Runs", o.RunsMissing)
	} else {
		d.p("- **%s runs** recorded, the first on %s and the last on %s.\n- **%d failed (%.1f%%).** By month: %s. By job: %s.\n"+
			"- %d run(s) stopped at the season gate, and %d row(s) never got an end status.",
			num(float64(o.Runs)), o.FirstRun, o.LastRun,
			o.Failed, 100*float64(o.Failed)/float64(o.Runs), counts(o.FailedByMonth), counts(o.FailedByJob),
			o.OffSeason, o.Unfinished)
		d.loss(o.RunLoss, "run")
		if o.RunsTruncated {
			d.p("**The ledger read stopped at %s records**, so the oldest runs are not counted.", num(readLimit))
		}
	}
	if o.FeedMissing != "" {
		d.absent("Notifications", o.FeedMissing)
	} else {
		d.p("- **%s notifications** in the feed. By kind: %s.\n- %d of them are stale-cache warnings.",
			num(float64(o.Notifications)), counts(o.ByKind), o.StaleCache)
		d.loss(o.FeedLoss, "notification")
		if o.FeedTruncated {
			d.p("**The feed read stopped at %s records**, so the oldest records are not counted.", num(readLimit))
		}
	}
	if o.MarkersMissing != "" {
		d.absent("Pages to the operator", o.MarkersMissing)
	} else {
		d.p("Pages to the operator, from the ops-alert markers: %s. A marker expires after 30 days, "+
			"so these counts are for %s and later only. They are not a season total.", counts(o.Markers), day(o.MarkersFrom))
	}
	start := time.Date(o.From.Year(), o.From.Month(), 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(o.Through.Year(), o.Through.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	d.p("**Cost: a manual step.** No store holds the AWS cost. Run this command with the account's credentials and add the monthly totals here. " +
		"The figures are gross of credits.")
	d.p("```bash\naws ce get-cost-and-usage --time-period Start=%s,End=%s --granularity MONTHLY \\\n"+
		"  --metrics UnblendedCost --group-by Type=DIMENSION,Key=SERVICE \\\n"+
		"  --filter '{\"Not\":{\"Dimensions\":{\"Key\":\"RECORD_TYPE\",\"Values\":[\"Credit\",\"Refund\"]}}}'\n```", day(start), day(end))
	d.decision()
}

func pct(v float64) string  { return fmt.Sprintf("%.1f%%", 100*v) }
func pct0(v float64) string { return fmt.Sprintf("%.0f%%", 100*v) }

func signed(m Mean) string {
	if m.N == 0 {
		return "no data"
	}
	return fmt.Sprintf("%+.2f", m.V)
}

func rhoDays(m Mean) string {
	if m.N == 0 {
		return "no data"
	}
	return fmt.Sprintf("%.3f (%d)", m.V, m.N)
}

func span(lo, hi int) string {
	if lo == hi {
		return strconv.Itoa(lo)
	}
	return fmt.Sprintf("%d to %d", lo, hi)
}

func occurrences(days []string) string {
	if len(days) == 0 {
		return "0"
	}
	return fmt.Sprintf("%d (%s)", len(days), strings.Join(days, ", "))
}

func counts(cs []Count) string {
	if len(cs) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(cs))
	for _, c := range cs {
		parts = append(parts, fmt.Sprintf("%s %d", c.Label, c.N))
	}
	return strings.Join(parts, ", ")
}

// num rounds to a whole number and groups the thousands.
func num(v float64) string {
	s := strconv.FormatInt(int64(math.Round(math.Abs(v))), 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if math.Round(v) < 0 {
		return "-" + s
	}
	return s
}

// cell makes a team name safe in a table. The name is free text from Fantrax.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ", "*", `\*`, "<", "&lt;").Replace(s)
}
