# Year Rollover

Rosterbot runs one baseball season at a time. Each winter the commissioner renews the Fantrax league for the next year. This runbook is the procedure to move the deployment to the renewed league. The first rehearsal was the 2026 to 2027 renewal, on 2026-12-12. The facts below come from that rehearsal.

## What a renewal changes

Fantrax renewal makes a new league, not a new season inside the old league.

| Item | Changes on renewal | 2026 value | 2027 value |
|---|---|---|---|
| League ID | Yes | `...3yrx` | `faocff5qmxkhny0a` |
| Every team ID | Yes. The ID suffix comes from the league. | `...mj203yvz` | `...mxkhnyf?` |
| Season window (from Fantrax) | Yes | 2026-03-25 to 2026-09-27 | 2027-03-24 to 2027-09-26 |
| Scoring periods | Can change | 25 | 26 |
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

1. Compare the IL and minors slot counts in the Fantrax league settings with `FANTRAX_IL_SLOTS` and `FANTRAX_MINORS_SLOTS`.
2. Compare the number of scoring periods and the playoff rounds with last season.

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
2. It releases the old team from the profile and from the team claim (`UserStore.ReleaseTeam`).
3. It starts connect **as the tenant** with the stored credentials. Connect names no team, so it takes the discovery branch and adopts the one team that Fantrax says those credentials control. A tenant who owns several teams gets `ambiguous_team` and chooses.

A tenant who never connected has no stored credentials. The rollover only releases the team, and the tenant's own first connect discovers it. The rollover refuses with 409 while a connect run is in flight.

### 4. Check after the change

1. Run `optimize --dry-run` locally with the new `.env`. The stop line must show the new season dates.
2. On MLB opening day, read the first `optimize` run in the run ledger. Its outcome must not be `off_season`.

## Open items found in the rehearsal

- **Past recap pages.** The recap site reads the deployment league ID. After the change, a rebuild of last season's weeks reads the new league. Decide how last season's pages stay tied to last season's league ID.
- **Period count.** The 2027 schedule has 26 periods, the 2026 schedule had 25. Run the playoff and GS-budget logic against the new schedule before opening day.
