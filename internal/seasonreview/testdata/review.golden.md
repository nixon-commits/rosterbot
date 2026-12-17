# 2026 season review

**Status:** numbers only. `rosterbot season-review` wrote this file on 2026-07-30 from the stores. The text and the decisions are still to write.

**Window:** 2026-07-06 to 2026-07-26 for sections 2 to 6, unless a section states a different one. A day is a UTC day, so the evening runs of a game day count for the next day.

## 1. Did the bot beat the league at lineup setting?

**Window:** 2 regular-season weeks, 2026-07-06 to 2026-07-19. **Sample:** 8 of 8 team-weeks, 4 teams. **Source:** the stored Fantrax roster snapshots, graded by the hindsight optimizer of the recap site. Efficiency is actual points divided by the points of the hindsight-optimal lineup, pooled over the weeks.

The win-loss record is not shown. The stores do not hold the regular-season pairings.

| Rank | Team | Weeks | Efficiency | Actual | Optimal |
|---|---|---|---|---|---|
| 1 | Gamma | 2 | 90.0% | 126 | 140 |
| 2 | **Alpha (rosterbot)** | 2 | 80.0% | 112 | 140 |
| 3 | Delta | 2 | 60.0% | 84 | 140 |
| 4 | Beta \| Co | 2 | 50.0% | 70 | 140 |

League pooled efficiency is 70.0%. The median team is at 70.0%.

**Playoffs:** 1 decided pairing(s).

| Round | Result | Winner efficiency | Loser efficiency |
|---|---|---|---|
| 1 (2026-07-20 to 2026-07-26) | Alpha 56, Beta \| Co 35 | 80.0% | 50.0% |

Regular season and playoffs together, for the teams that played a round. A bye or an eliminated week counts for nothing.

| Rank | Team | Weeks | Efficiency | Actual | Optimal |
|---|---|---|---|---|---|
| 1 | **Alpha (rosterbot)** | 3 | 80.0% | 168 | 210 |
| 2 | Beta \| Co | 3 | 50.0% | 105 | 210 |

Trend of the bot's team, from the Lineup Gap Store:

| Month | Graded days | Efficiency |
|---|---|---|
| 2026-07 | 1 | 80.0% |

**Decision:** (to write)

## 2. Which projection system ranked players best?

**Window:** graded days from 2026-07-06 to 2026-07-08. **Sample:** the days and player-days in the table. **Source:** the Analysis Store. ρ is the Spearman correlation between projected and actual points on one day, averaged over the days. A day with fewer than three players, or with equal points for all of them, has no ρ. Bias is projected minus actual, in points per game.

| System | Graded days | Player-days | Mean daily ρ (days) | Hitter ρ (days) | Pitcher ρ (days) | MAE | Hitter bias | Pitcher bias (before / from 2026-07-07) |
|---|---|---|---|---|---|---|---|---|
| good | 3 | 12 | 1.000 (3) | 1.000 (3) | no data | 1.00 | +1.00 | +1.00 / +1.00 |
| bad | 3 | 12 | 0.333 (3) | 0.333 (3) | no data | 0.67 | +0.33 | -3.00 / +0.00 |

The mean daily ρ ranks hitters and pitchers in one list. The optimizer ranks each role alone, so read the two role columns before a decision.

Paired by day, so each comparison is on the same slates. SE is the standard error of the mean difference.

| Comparison | Days | Mean Δρ | Mean ÷ SE | First is better on |
|---|---|---|---|---|
| good vs bad | 3 | +0.667 (sd 1.155) | 1.0 | 1 of 3 (33%) |

**Decision:** (to write)

## 3. Does a recency blend help?

This command does not run the replay. The replay needs a Fantrax session, and it grades each strategy on each day. **Window to use:** 2026-07-06 to 2026-07-26. **Sample:** the replay prints its day count.

```bash
go run . backtest --recency-experiment --dates 2026-07-06:2026-07-26
```

Record the realized points and the mean daily gap of each strategy. Record the base system too: the replay blends on the system in `experimentSystem` (`cmd/backtest.go`), which can differ from the production system.

**Decision:** (to write)

## 4. Did the games-started gate help or hurt?

**Window:** 2026-07-06 to 2026-07-26. **Sample:** 2 of 21 days have a usable projection snapshot, and 0 more are stale. **Source:** the projection snapshots.

- Starts suppressed by the gate: **2** (12.0 projected points, gross).
- Starts protected by the weekly minimum: **0** (0.0 projected points, gross).
- Probable-starter days on the roster: 4, which is 14.0 for each seven days.
- Weekly minimum: no snapshot recorded one.
- Rotation supply: 2.8 starts a week over 2 days, no cap recorded.

Alerts in the activity feed, 2026-07-06 to 2026-07-26:

- Weekly minimum at risk: 1 (2026-07-07).
- Announced starter on the injured list: 0.

**Decision:** (to write)

## 5. Is the hourly cadence worth it?

**Window:** 2026-07-06 to 2026-07-07. **Sample:** 6 scheduled lineup runs on 2 days with a matchup. 0 day(s) with no matchup are left out. **Source:** the run ledger for runs, the activity feed for pushes.

| Regime | Days | Hourly runs / day | Lineup pushes / day | No-op share (runs with no push) | Same-day repeat moves |
|---|---|---|---|---|---|
| hourly `--matchup` (2026-07-06 to 2026-07-06) | 1 | 2.0 | 2.0 | 0% | 33% of 3 moves |
| today only (2026-07-07 to 2026-07-07) | 1 | 4.0 | 2.0 | 50% | 0% of 1 moves |

A run with no push is not always a run with no change. Since 2026-11-18 (rosterbot-jyt0.5) the bot applies a change under the push threshold and does not send it. After that day, each no-op share is an upper limit.

Push gains, the complete window: **3 pushes**, 2026-07-06 to 2026-07-07. Median 3.5 points, smallest +0.50.

| Gain in points | under 1 | 1 to 2 | 2 to 5 | 5 to 10 | 10 or more |
|---|---|---|---|---|---|
| Share of pushes | 33% | 0% | 33% | 0% | 33% |

Of these pushes, 67% came in the hour of the first run (14:00 UTC) and 0% from 00:00 to 03:59 UTC.

Push gains, the 30 days to the last push: **3 pushes**, 2026-07-06 to 2026-07-07. Median 3.5 points, smallest +0.50.

| Gain in points | under 1 | 1 to 2 | 2 to 5 | 5 to 10 | 10 or more |
|---|---|---|---|---|---|
| Share of pushes | 33% | 0% | 33% | 0% | 33% |

Of these pushes, 67% came in the hour of the first run (14:00 UTC) and 0% from 00:00 to 03:59 UTC.

1 of 4 lineup records have no gain in the text. They are failure records.

**Decision:** (to write)

## 6. What did it cost to run?

**Window:** 2026-07-06 to 2026-07-26. **Source:** the run ledger and the activity feed of one user, the user that this command ran for.

- **9 runs** recorded, the first on 2026-07-06 and the last on 2026-07-08.
- **2 failed (22.2%).** By month: 2026-07 2. By job: optimize 1, waivers 1.
- 0 run(s) stopped at the season gate, and 0 row(s) never got an end status.

- **6 notifications** in the feed. By kind: lineup 5, alert 1.
- 1 of them are stale-cache warnings.

Pages to the operator, from the ops-alert markers: task failure 2, CloudWatch alarm 0, overdue heartbeat 1, build drift 0. A marker expires after 30 days, so these counts are for 2026-06-30 and later only. They are not a season total.

**Cost: a manual step.** No store holds the AWS cost. Run this command with the account's credentials and add the monthly totals here. The figures are gross of credits.

```bash
aws ce get-cost-and-usage --time-period Start=2026-07-01,End=2026-08-01 --granularity MONTHLY \
  --metrics UnblendedCost --group-by Type=DIMENSION,Key=SERVICE \
  --filter '{"Not":{"Dimensions":{"Key":"RECORD_TYPE","Values":["Credit","Refund"]}}}'
```

**Decision:** (to write)
