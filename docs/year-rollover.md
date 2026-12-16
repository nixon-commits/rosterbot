# Year Rollover

Rosterbot runs one baseball season at a time. Each winter the commissioner renews the Fantrax league for the next year. This runbook is the procedure to move the deployment to the renewed league. The first rehearsal was the 2026 to 2027 renewal, on 2026-12-12. The facts below come from that rehearsal.

## What a renewal changes

Fantrax renewal makes a new league, not a new season inside the old league.

| Item | Changes on renewal | 2026 value | 2027 value |
|---|---|---|---|
| League ID | Yes | `...3yrx` | `faocff5qmxkhny0a` |
| Every team ID | Yes. The ID suffix comes from the league. | `...mj203yvz` | `...mxkhnyf?` |
| Season window (from Fantrax) | Yes | 2026-03-25 to 2026-09-27 | 2027-03-24 to 2027-09-26 |
| Scoring periods | Can change | 25: regular 1-22, playoffs 23-25 | 26: regular 1-23, playoffs 24-26 |
| Playoff format | Can change | 3 rounds, 6 teams | Same |
| Period 1 length | Can change | 12 days | 5 days |
| All-Star (14-day) period | Can change | 16 | 17 |
| Scoring weights | Can change | — | Same as 2026 |
| League members | Can change | `jimmydyl` | `Make Baseball Played Again` |
| Fantrax API pin | No | 189.0.1 | 189.0.1 (passes) |

The renewed league has its full schedule soon after the renewal. In the rehearsal, the 2027 schedule was available in December.

## Why a missed rollover is silent

The season gate (`cmd/season_gate.go`) reads the season window from the configured league. If the deployment still points to last year's league, the gate reads last year's window. Every day of the new season is then outside that window. All in-season jobs stop as "off-season", exit 0, and page nobody. The bot sets no lineups for the whole season.

The stale-league guard (`staleLeague` in `cmd/season_gate.go`) changes that stop into a failure when the window belongs to a finished season. It uses the opening-day rule: the old league becomes stale on MLB opening day of the new year, not before. The guard does not page in the winter, so it is a last line of defense on opening day. It does not replace this procedure.

## Procedure

Do these steps after the renewal and before MLB opening day. The season gate keeps all in-season jobs stopped until the new season starts, so you can do the deployment steps early.

### 1. Read the new IDs (read-only)

1. Get the new league ID from the league URL: `https://www.fantrax.com/fantasy/league/<league-id>/home`.
2. Run these commands with the new ID set in the shell. The `.env` loader does not replace a variable that is already set.

```bash
FANTRAX_LEAGUE_ID=<new-id> go run . version-check
```

```bash
FANTRAX_LEAGUE_ID=<new-id> go run . scoring
```

```bash
FANTRAX_LEAGUE_ID=<new-id> go run . optimize --dry-run --no-cache
```

3. Make sure that the `optimize` stop line shows the new season dates with `season bounds from fantrax`.
4. Compare the `scoring` output with the same command for the old league.
5. Find the new team ID for the operator's team in the new league. `GetScoringPeriodsAndTeams` returns the team ID to name map.

### 2. Check the league settings

1. Compare the IL and minors slot counts in the Fantrax league settings with `FANTRAX_IL_SLOTS` and `FANTRAX_MINORS_SLOTS`. Each run reads these counts from the league, and uses the environment values only if the league does not give them.
2. Compare the number of scoring periods and the playoff rounds with last season. A different period count alone needs no code change. See "Schedule shape" below.

### 3. Update the deployment

1. Update the `FANTRAX_LEAGUE_ID` and `FANTRAX_TEAM_ID` secrets (`infra/infra.go`, the task `Secrets` map).
2. Update the local `.env`.
3. Make sure that new tasks read the new league ID. Connect discovers the team in the league that `FANTRAX_LEAGUE_ID` names when it runs. A rollover before this step finds last season's team again.
4. On the dashboard Tenants page, click **Roll over** for each tenant (`POST /v1/tenants/{id}/rollover`). See "Tenant rollover" below.
5. Read each tenant's connect run (the **Runs** button). The verdict must be verified, with the new team ID.

### Tenant rollover

After a renewal, every tenant's stored team is last season's team. Without the rollover, three paths fail:

- Connect checks the stored team against the new league's `MyTeamIDs`, answers `team_not_owned`, and tells the tenant to fix credentials that are correct.
- A tenant who enters credentials again gets the same result, because the API copies the stored team onto the record that connect checks.
- **Set team** refuses to move a tenant to a different team.

**Roll over** (`RolloverTenant`, `internal/lineupapi/rollover.go`) does these steps in this order:

1. It sets the connection to `pending` with no team. From this write on, scheduled runs for the tenant are refused, so no run uses last season's team in the new league.
2. It releases the old team from the profile, from the stored league memberships, and from the team claim (`UserStore.ReleaseTeam`).
3. It starts connect **as the tenant** with the stored credentials. Connect names no team, so it takes the discovery branch and adopts the one team that Fantrax says those credentials control. A tenant who owns several teams gets `ambiguous_team` and chooses.

A tenant who never connected has no stored credentials. The rollover only releases the team, and the tenant's own first connect discovers it. The rollover refuses with 409 while a connect run is in flight.

### 4. Check after the change

1. Run `optimize --dry-run` locally with the new `.env`. The stop line must show the new season dates.
2. On MLB opening day, read the first `optimize` run in the run ledger. Its outcome must not be `off_season`.
3. On the first day of playoff round 1 (2027-09-06), read the first `optimize` run. It must not stop with "Not in the playoff bracket" or "bye or eliminated" for a team that is in the playoffs. See "Schedule shape" below.

## Schedule shape

The code reads every period number, playoff round and GS limit from Fantrax. No code holds a fixed period count. Checked 2026-12-12 against the live 2027 schedule:

| Check | Result |
|---|---|
| Fixed period numbers in `internal/` and `cmd/` | None. Playoff periods come from each bracket round's `ScoringPeriod`. |
| `ClassifyScoringDay` | Periods 1-23 are scoring days. 2027-03-23 and 2027-09-27 are outside the season. |
| Matchup week numbers | Week equals period for 1-23 (345 entries = 23 x 15). |
| `FindJustEndedPeriod` (gs-check, grade) | 2027-09-06 gives 23. 2027-09-27 gives 26, so the final round gets checked. |
| GS limits (live per period) | Period 1 (5 days): min 7, max 9. Period 17 (14 days): 15/19. Other periods: 10/12. |
| Recap site | Counts weeks from the data. Before week 1 completes, it stops with "No completed matchup weeks yet". |

**One condition that only the season can test.** Before the regular season ends, the bracket holds only seed placeholders ("Seed 4" vs "Seed 5"). Until Fantrax puts the real teams in the bracket, every playoff day reads as "no scoring matchup", and `PlayoffStatusFor` returns `PlayoffNotSeeded`. If the bracket is still unfilled on the morning of the first playoff day, `optimize` stops for a team that is in the playoffs. In 2026 Fantrax filled the bracket in time, and optimize ran in round 1. Step 4.3 checks this.

`PlayoffNotSeeded` is the zero value of `PlayoffStanding`. A nil bracket, a period that is not a round, and an unseeded team all return the same `PlayoffStatus{}`. Current callers ask only about playoff periods and check for a nil bracket first. A new caller must do the same.

## Open items found in the rehearsal

- **Past recap pages.** The recap site reads the deployment league ID. After the change, a rebuild of last season's weeks reads the new league. Decide how last season's pages stay tied to last season's league ID.
