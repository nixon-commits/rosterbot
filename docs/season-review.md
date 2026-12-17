# The season review command

`rosterbot season-review` writes the end-of-season review as markdown. It has the same six sections as the first review, [season-reviews/2026.md](season-reviews/2026.md). The command writes the numbers. A person writes the text and the decisions.

## When to run it

- Run it four or more days after the final. Fantrax corrects points for some days after a game, and the cache keeps the last three periods open for that reason.
- `FANTRAX_LEAGUE_ID` and `FANTRAX_TEAM_ID` must name the league of that season. A renewed league has new IDs (see [year-rollover.md](year-rollover.md)). After a rollover, give the old ones.
- The season gate does not stop this command.

## How to run it

```bash
STATE_BUCKET=<state-bucket> ROSTERBOT_USER_ID=<tenant-id> FANTRAX_LEAGUE_ID=<league-id> FANTRAX_TEAM_ID=<team-id> go run . season-review --out docs/season-reviews/2027.md
```

Without `STATE_BUCKET`, the command reads the local directories (`.cache/`, `.analysis/`, `.backtest/` and the others). A complete season on S3 takes some minutes, because the command reads several thousand small objects.

| Flag | Use |
|---|---|
| `--out` | The file to write. The default is standard output. |
| `--force` | Replace the `--out` file. Without it, the command refuses, because a finished review has text that the command cannot write again. |
| `--season` | The season year. The default is this year, or last year before April. |
| `--through` | The last day to count, in all sections. The default is the last day of the season. |
| `--capture-split` | Report the pitcher bias before and from this day. Use it if the hour of the shadow capture changed in the season. |
| `--gate-from` | The first day of section 4. Use it if the gate changed in the season. |

## What each section reads

| Section | Source | Sample that it prints |
|---|---|---|
| 1. Efficiency | Fantrax roster snapshots in the cache, the Lineup Gap Store | Team-weeks read, of the team-weeks expected |
| 2. Rank skill | Analysis Store | Days and player-days for each system |
| 3. Recency blend | None. It prints the replay command, which needs a Fantrax session | The replay prints it |
| 4. Games-started gate | Projection snapshots, activity feed | Days with a usable snapshot, of all days |
| 5. Cadence | Run ledger, activity feed | Runs, days and pushes |
| 6. Operations and cost | Run ledger, activity feed, ops-alert markers | Records |

A section with no data gives the reason. It does not print a zero.

## What the command does not do

- It does not write to a store. `cache.ReadOnlyStore` keeps the cache writes of the process in memory.
- It does not log in to Fantrax and it sends no request to Fantrax. `fantrax.NewStoredClient` refuses both. If the stores do not hold the data, the section says so. It reads the weights and the slots from `fantrax-league-rules-<league-id>`. For the 2026 season only the four older keys exist, so it builds the rules from them, in memory. If a part is absent or empty, section 1 stops with the reason.
- It can read the public MLB statsapi, for a game log that is not in the cache.

## Known limits

- **Cost is a manual step.** No store holds it. Section 6 prints the Cost Explorer command with the dates filled in. Run it and add the monthly totals.
- **The win-loss record is absent.** The stores do not hold the regular-season pairings. Section 1 counts each team in each regular-season week, which is correct in a league with an even number of teams.
- **Ops-alert markers expire after 30 days.** Section 6 counts them only if the window ended less than 30 days ago, and then for the last 30 days only.
- **One user.** The ledger and the feed are read for `ROSTERBOT_USER_ID` only.
- **An MLB game log that cannot be read leaves zero points.** Section 1 names each such player and day. If the read failed, run the command again. If the name stays in the list, MLB does not know the player by that name, and a second run does not help. In 2026 there is one: Jake Latz, whom MLB lists as Jacob Latz, on 2026-05-02. Keep the computer awake for the run.
- **A lost record is reported.** The readers of the run ledger and the activity feed drop an object that they cannot read. The command counts the objects in the bucket and prints the difference. If it prints one, run the command again. If the count is not possible, or stops at its limit of 20,000 objects, sections 5 and 6 say so. A local run has no such check.
- **A snapshot that cannot be read is reported.** Section 4 counts it apart from a day with no snapshot.
- **The team must be in the league.** If `FANTRAX_TEAM_ID` is not a team of the season's league, section 1 stops with the reason.
- **A day is a UTC day.** The hourly runs from 00:00 UTC belong to the evening of the day before. Section 5 names the runs that it leaves out for this reason after the last matchup day.
- **Small changes have no push.** From 2026-11-18 a change under two points is applied and not sent. From 2027, the share of runs with no push is an upper limit for the share with no change.

## Check against the 2026 review

The command ran on the production stores on 2026-12-15, with `--season 2026 --through 2026-09-14 --capture-split 2026-08-21 --gate-from 2026-08-19`. A second run without `--through` gave playoff rounds 2 and 3.

### Section 1: efficiency

Each cell has efficiency, actual points and optimal points, for weeks 1 to 22.

| Team | Committed | Production stores | Local cache |
|---|---|---|---|
| Houston Swang and Bang | 81.3%, 14,798 / 18,200 | same | same |
| BT95 | 78.1%, 11,551 / 14,784 | 78.1%, 11,548 / 14,781 | same |
| Intentional Balk | 76.5%, 13,107 / 17,144 | 76.5%, 13,109 / 17,146 | same |
| jimmydyl | 76.4%, 14,023 / 18,357 | 76.4%, 14,023 / 18,356 | same |
| DillonP33 | 74.2%, 11,958 / 16,116 | 74.2%, 11,958 / 16,118 | same |
| Voradakis | 73.7%, 12,316 / 16,704 | same | same |
| Pfaadt Wood Kings | 73.2%, 15,912 / 21,732 | 73.2%, 15,910 / 21,735 | same |
| Yordan's Schlong | 73.1%, 15,004 / 20,515 | **73.0%**, 14,993 / 20,534 | same |
| BigZ4 | 71.2%, 10,378 / 14,584 | 71.2%, 10,388 / 14,592 | same |
| Finding Nimmo | 69.2%, 12,189 / 17,622 | same | same |
| League pooled / median | 74.7% / 74.0% | same | same |
| Record | 14-8 and the others | absent | absent |

| Playoffs | Committed | Production stores | Local cache |
|---|---|---|---|
| Round 1 | 796-663 (86.7 / 78.9%), 605-515 (80.2 / 84.4%) | same | same |
| Round 2, Houston | 680-659 (83.6 / 71.1%) | 682-659 (83.7 / 71.1%) | same |
| Round 2, Pfaadt | 712-666 (76.1 / 80.2%) | 714-666 (76.2 / 80.2%) | same |
| Round 3 | 596-580 (80.0 / 79.1%) | 596-578 (80.0 / 78.9%) | same |
| Full season, Houston | 81.6%, 16,870 / 20,676 | 81.6%, 16,872 / 20,678 | same |
| Full season, jimmydyl | 76.7%, 15,294 / 19,941 | 76.7%, 15,294 / 19,940 | same |
| Full season, Intentional Balk | 76.7%, 13,622 / 17,754 | 76.7%, 13,624 / 17,756 | same |
| Full season, Voradakis | 74.0%, 12,979 / 17,544 | same | same |
| Full season, Pfaadt | 73.5%, 17,204 / 23,400 | 73.5%, 17,202 / 23,405 | same |
| Full season, Yordan's | 73.0%, 15,663 / 21,442 | **72.9%**, 15,652 / 21,461 | same |

**Cause of the differences:** the input, not the code. The same binary on the operator's local cache gives each committed number exactly. The two caches got the roster snapshots from Fantrax on different days. Of 1,870 snapshots, 972 differ, in points, MLB team or position eligibility.

### Sections 2 to 6

| Number | Committed | Command | Cause of a difference |
|---|---|---|---|
| steamer-ros: days, ρ, MAE, hitter bias, pitcher bias | 69, 0.204, 5.03, -0.07, -2.08 / +1.98 | same | |
| atc-ros | 66, 0.173, 5.15, +0.35, -1.98 / +1.62 | same | |
| depthcharts-ros | 70, 0.172, 5.13, +0.36, -2.22 / +1.89 | same | |
| thebatx-ros | 69, 0.151, 5.14, +0.33, -2.57 / +1.46 | same | |
| steamer vs depthcharts | 68 d, +0.026, sd 0.122, 40 | same | |
| steamer vs atc | 65 d, +0.024, sd 0.121, 38 | same | |
| steamer vs thebatx | 68 d, +0.052, sd 0.133, 48 | same | |
| atc vs depthcharts | 65 d, +0.002, sd 0.111, 36 | same | |
| Bot's efficiency: June, July, August, September | 72.4, 76.4, 74.6, 78.8% | same | |
| Recency replay | 8,512 for no blend, and the others | not computed | It needs a Fantrax session |
| Gate: snapshot days, suppressed, starter-days | 26, 0, 46 (12.4 a week) | same | |
| Weekly cap and minimum | 12 and 10 | same | |
| Minimum alert, injured-list alert | 1 and 0 | same | |
| Rotation supply | 105 to 110% of the cap | 133% | The committed figures are for the weeks of 3, 10 and 17 August only. Those weeks give 108, 105 and 110% from the same snapshots. The next three weeks give 138, 137 and 140%, and the command uses the complete window. |
| Hourly `--matchup`: days | 78 | 80 | The committed count has days with a push. The command counts days with a run, because a day with no push is also a result. |
| Hourly `--matchup`: runs a day | 13 | 13.8 | Same cause, and rounding. |
| Hourly `--matchup`: pushes a day | 12.5 | 13.0 | 12.5 is 1,084 lineup records divided by 87 push days, for both regimes together. The command divides the pushes of the regime by its own days. |
| Hourly `--matchup`: repeat moves | 76% of 5,575 | 78% of 5,575 | **Not proven.** The number of moves is the same. Four definitions of a repeat gave 43 to 78%, and none gave 76%. |
| Today only: days, runs, pushes | 9, 13.2, 3.7 | same | |
| Today only: no-op share | 72% | 77% | The committed share is 1 − 33 pushes ÷ 119 runs. But 6 of the 33 pushes are from the daily `--matchup` run, which is not in the 119. The correct share is 92 ÷ 119 runs with no push. |
| Days left out | not stated | 1 (2026-09-14) | 4 runs of that UTC day started on the evening of 2026-09-13. The document says so. |
| Pairs without the withheld captures | not stated | steamer vs atc 63 d, +0.024, 37. steamer vs thebatx 66 d, +0.054, 47. | New table. The committed pairs include the known stale captures, and the first table still does too. |
| Today only: repeat moves | 22% of 212 | same | |
| Last 30 days: pushes under 1 point, median | 45%, 3.4 | same | |
| Last 30 days: first run, evening runs | 31%, 25% | 31%, 23% | **Not proven.** The share is 23 to 24% for each 30-day window that was tried. |
| Runs recorded | 2,708 | 2,702 | The command reads one user. The bucket has 7 more runs of other users, and one operator run started after the review was written. |
| Failed runs | 77 (2.8%) | 70 (2.6%) | One of the 7 is the failed run of another user. **The other 6 are not proven.** The committed August count (57) agrees with the bucket, and the bucket has 71 failed rows. |
| Notifications | 1,455 | 1,443 | One user. The bucket has 1,455. |
| Lineup, alerts | 1,084 and 117 | 1,078 and 111 | One user. The bucket has the committed numbers. |
| Prospects, claims, trades, waivers, checks | 91, 80, 42, 31, 10 | same | |
| Stale-cache warnings | 110 | same | |
| Pages: tasks, alarms, drift, heartbeat | 6, 14, 1, 22 | absent | The markers expired after 30 days. |
| AWS cost | $2.14 to $37.83 a month | absent | Manual step. |
