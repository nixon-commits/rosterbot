# Football jobs and the Football tab for stored Sleeper leagues - design

Date: 2026-12-15
Bead: `rosterbot-10r4`
Status: Approved by the user on 2026-12-17, with the recommendation for each of
D1 to D4.
Extends `2026-08-21-sleeper-memberships-design.md` and
`2026-09-22-sleeper-multi-league-pickups-offers-design.md`.

Each fact has one of these marks:

- **[M]** measured on 2026-12-15, in the code at 1fd140d, in production with
  read-only requests, or on the public Sleeper API.
- **[A]** assumed. Nobody checked it.
- **[D]** stated in the documentation of the provider.

## Purpose

A user can store Sleeper leagues in Settings, but no job reads them [M]. The
Football tab shows one league, and the deployment variable `SLEEPER_LEAGUE_ID`
selects it [M]. After this work, a user adds a Sleeper league in Settings and
the Football tab shows the standings of that league. No variable change and no
deploy are necessary.

**Goals**

- `football-values` captures each Sleeper league that an active user stored.
- The Football tab has a league selector.
- Trade and pickup alerts go to each user who wants them, one time.
- The current league keeps its data, its keys and its alerts.

**Not goals**

- Writes to Sleeper.
- Sleeper leagues as rows on the baseball dashboard. The approved baseball
  design excludes them from version 1.0 [M].
- Offer alerts for a user other than the operator.
- Football in the iOS app. No Swift file there reads football data [M].

**This design fails if** one of these conditions occurs:

- A user gets the private offers of another person.
- One bad league stops the alerts of the other leagues.
- The operator gets the same alert two times.

## The state today

| Fact | Mark |
|---|---|
| Two users are active. Both stored the same six Sleeper leagues, with the same Sleeper user id. | [M] |
| One of the two signed up alone, and its Fantrax connection is not usable. The dispatcher skips it. | [M] |
| That second account may belong to the operator. | [A] |
| `football-trades`, `football-pickups` and `football-offers` find their leagues from `SLEEPER_USER_ID`. `football-values` uses `SLEEPER_LEAGUE_ID`. The bead says that all of them use one league. That is out of date. | [M] |
| The four football jobs run one time for the deployment. Their ledger rows have no user id. | [M] |
| `football-values` has 125 daily partitions, 2026-08-13 to 2026-12-15, with no gap, 154 KB for each day. | [M] |
| Glue has two tables, `grades` and `recap_access_logs`. **No Athena table reads football data.** The task text expected one. | [M] |
| A `dynasty.Row` has no league id. Two leagues in one partition would merge, because Sleeper numbers the rosters from 1 in each league. | [M] |
| `football.json` and `football-trades.json` are public. The trades file has the trades of all six leagues. | [M] |
| `POST /v1/memberships` checks only the length of `league_id` and `team_id`. It does not ask Sleeper. | [M] |
| Sleeper makes a new league id for each season. `previous_league_id` points to the old one. The chain of the current league has five seasons. | [M] |
| The current league is `1312135439800356864`. The 12 team names in `football.json` agree with this league and not with the other dynasty league. The SSM value was not read. | [M] for the names, [A] for the SSM value |

Two results from these facts control the design:

1. **The shared-league case is not a future case.** It exists in production.
   An alert for each user would send the same alert two times to the operator's
   phone, because Pushover has one key for the deployment.
2. **A stored Sleeper user id is not proof of identity.** It is the `TeamID`
   of the membership, and it can be empty [M]. Any user can type any
   Sleeper username. This is correct for public data. It is not correct for
   private offers.

## Approaches

**A. One task for each user.** The dispatcher gets a second admission rule, and
each task loops over the leagues of its user. This agrees with the baseball
jobs. It needs a second tenant roster, fetches a shared league one time for
each user, and gives the trade log several writers.

**B. One task for the deployment, which loops over leagues and sends to each
user (recommended).** The job reads the directory, makes the set of different
leagues, fetches each league one time, and then delivers to each user of that
league. The dispatcher, the roster and the alert rules do not change.

**C. No job. The API computes the standings for each request.** The 2026-08-21
design chose this for detail views. It cannot send alerts and it keeps no
history. The API Lambda would also have to parse the 14.6 MB player file [M for
the size].

The baseball jobs need approach A for one reason: each process carries the
Fantrax credential and the session of one user. The football jobs read public
data and carry no user credential, so that reason does not apply to them.

## 1. Launch rule

**Recommendation: no launch for each user, and no change in the dispatcher.**
The football jobs stay deployment jobs. A user gets football data because the
job reads the stored leagues of all active users (`ListActive`). A usable
Fantrax connection is not a condition. The task role can already read the
identity table [M].

The flood that the Fantrax gate stops cannot occur here. A user with no Sleeper
league adds no task, no ledger row and no alert.

**Rejected: a second admission rule in `lambda/dispatch`.** The dispatcher
publishes one roster object for the heartbeat [M]. A football dispatch would
replace the baseball roster. The heartbeat would then report that the baseball
jobs of a Sleeper-only user never ran. Two rosters would prevent this, but
approach B does not need them.

**Rejected: remove the `Usable()` gate.** It brings back the alert flood.

## 2. One job for each league or for each user

**Recommendation: one job run, one fetch for each different league, one
delivery for each (event, user).**

Requests to Sleeper for each run, counted from the code [M]. The trades line is
for week 15, because the job reads each week from week 1:

| Job | For each run | For each league |
|---|---|---|
| `football-values` (daily) | 1 player file, if the 24 h cache is old | 4 |
| `football-trades` (4 times each day) | 3, and the player file as above | 17 |
| `football-pickups` (daily) | 3, and 1 new player file | 5 |

This gives 77 requests for each league for each day. StatsGuy gets 2 requests
for each 8 h cache period. The number of leagues or users does not change that.

| Situation | Approach B, requests each day | Approach A |
|---|---|---|
| Today: 2 users, the same 6 leagues | about 462 | up to 924 |
| 10 users, 20 different leagues, 5 each | about 1,540 | up to 3,850 |

The shared cache could lower the numbers for approach A, but not when the tasks
start together [A].

Rate: the trades run takes about 20 s for 6 leagues and 102 requests [M], which
is about 300 requests each minute. Sleeper asks for less than 1,000 each minute
for each IP address [D]. A loop in sequence stays below the limit at all league
counts. **Keep the loop in sequence.** 50 leagues would take about 3 minutes
[A, linear].

**Limit: 100 different leagues for each run.** One user can store 50 leagues
[M]. The job takes the operator's leagues first. Then it takes the first league
of each other user, then the second, and so on. One user thus cannot use the
full limit. Above the limit, the job prints the leagues that it did not take
and exits 1, because the operator must then act.

**Effect on the ops alerts.** The alerts group on (command, user). The user
stays empty, so the streak history and the heartbeat continue without a change.
One failed job gives one alert, not one for each user. The run output names the
league that failed.

- Sleeper returns HTTP 404 for a wrong league id [M]. The job skips that league
  and prints its id. The run continues and exits 0. A wrong id
  from a user must not alert the operator each day.
- Another failure of one league does not stop the other leagues. The run exits
  1 at the end, as it does today [M].
- If the directory read fails, the job uses the operator's leagues and exits 1.
  The current league then has no gap.

**Rejected: one task for each user, or for each (user, league).** See approach
A. Two tasks in one league also race on the trade log, because its append is a
read, a merge and a write with one permitted writer [M].

## 3. Value store

**Recommendation:**

- The current league keeps `analysis/football-values/dt=<date>/`.
- Each other league gets `analysis/football-values/league=<id>/dt=<date>/`.
- Each new `Row` and `Coverage` line has `league_id` (`omitempty`). Old lines
  stay without it. Absent means the current league.
- Nothing moves and nothing is written again.

`ndjsonstore` already skips keys that start with `league=` when it reads the
store of the original league, and the Infra listers do the same [M]. The
standings of the current league thus cannot include rows of another league.

**The current league** is a constant in the code, `1312135439800356864`. A
league is the current league if its id is this constant, or if the constant is
in its `previous_league_id` chain. The keys then stay the same in 2027 with no
change by the operator. If a request in the chain fails, the job fails that
league for that run. It must not write to a wrong prefix.

`FootballValues` is not `PerLeague` today, so its prefix ignores a league [M].
Step 1 sets that flag. The flag then means "one league of the sport of the
artifact", and its comment must say so. Football code must always give the
league to `statestore.ForLeague`, with an empty value for the current league.
It must never use `ROSTERBOT_LEAGUE_ID`, which is the Fantrax league of the
run. A test must protect this rule.

**Athena:** there is no football table, so there is nothing to migrate. A later
table can use `league` as an injected partition, as `grades` uses `user` [M].
The partitions of the current league have no `league=` segment, so such a table
would need a second location for them.

**Size:** 154 KB for each league for each day is about 55 MB each year.

**Infra page:** it does not show the other leagues, because the listers skip
them. The job prints `football-values: wrote N of M leagues` each time, and it
exits 1 if a league failed.

**Rejected: move all partitions below `league=`.** It rewrites 125 days of data
that cannot be made again, and it gives nothing to the reader.
**Rejected: one partition with a league column.** Writes replace the full
object, so one failed league would remove or block the others.

## 4. Markers

**Recommendation:** the operator keeps the marker keys of today. Each other
user gets a `user=<uid>/` segment.

| Marker | Operator (no change) | Other user |
|---|---|---|
| Trades | `football/trades/<txn>` | `football/trades/user=<uid>/<txn>` |
| Pickups | `football/pickups/<league>-<item>` | `football/pickups/user=<uid>/<league>-<item>` |

The order stays check, send, mark, for each (event, user). A marker failure
gives a duplicate and never a lost alert.

**First run for a new user.** 115 objects are in the trades prefix today [M]. A
new user must not get old trades. The alert switch (D2) thus stores a time and
not only a yes or no: `alerts_since` on the membership, empty when alerts are
off. Send a trade only if it completed after that time. The rule needs no
marker, and its result is the same on each run. The operator has no such limit
and keeps the 14-day rule of today.

**Trade log.** One writer stays, so the append stays safe. The job grades a
trade if one user of that league has no marker for it. A second grade is safe,
because the merge keeps the first row [M].

**Pickup baseline.** One pointer holds the baseline for all leagues today. Any
failed league, failed send or unsent item holds it for all of them [M]. This is
rare today: 1 of the last 21 runs held it, on 2026-12-15, for 3 unsent items
[M]. With the leagues of other users, a hold would occur more often [A]. One
league that always fails would hold it for all users, up to the limit of 14
days. Each league must have its own baseline:
`football/pickups-snapshot/league=<id>/latest.json`, for all leagues. A league
with no own baseline reads the shared object, so the change loses no event. The
first run writes a baseline for each league, also for a league that it must
hold. That league gets a copy of the old capture.

The job continues to write the shared object on each run. Two things need it:
the first baseline of a new league, and the Infra page. That page skips
`league=` keys and reports this object as stale after two days [M]. One file is
121 KB [M].

**Delivery.** `notify` has one recipient for each process today, but the feed
sink and the APNs sink take the user id in their constructors [M]. The job
builds one dispatcher for each user, with the notification store of that user
(`statestore.ForTenant`). The football jobs must not also call the global
`notify.Send`, which is bound to the operator [M]. That would send the
operator's alert two times.

**Only the user `OPERATOR_USER_ID` gets the Pushover sink.** Other users get
the activity feed and APNs. The key for a duplicate is the user id, not the
Sleeper user id. If one person has two accounts and switches both on, each
account gets the alert.

**Rejected: a user segment for the operator also.** Each old trade less than 14
days old would be sent again, or the old markers would have to be copied.

## 5. League selector

**Recommendation: two new routes that need a session.**

```
GET /v1/football/standings?league_id=<id>
GET /v1/football/trades?league_id=<id>
```

| Request | Answer |
|---|---|
| A Sleeper league on the caller's account, with data | 200 and the stored bytes |
| A league on the account, with no data yet | 404, "No data yet. The next daily run collects it." |
| A league that is not on the account, or a Fantrax league | 403, the same text for all cases |
| No `league_id`, an empty one, or two of them | 400 |

**No `league_id` gives 400.** This is different from the baseball routes, which
return the original league [M]. Those routes have old clients. These have none.
A default would show the operator's league to a user who is not in it.

The bearer caller uses the leagues of the default tenant, as on the baseball
routes [M].

**Data.** The jobs write one private view for each league:
`football/views/league=<id>/standings.json` and `.../trades.json`. All leagues
have the segment here, the current league included, because this prefix is new.
`football-values` writes the standings after it writes the store, and
`football-trades` writes the trades. The second render at 15:00 is then not
necessary for them. The Lambda needs one new read grant, `football/views/*`.
The Lambda uses the stored league id for the key, never the id from the request
[as today for baseball, M].

**Tab.** A selector lists the Sleeper leagues from `GET /v1/memberships`. The
browser keeps the last selection. With one league there is no selector. With no
league the tab shows a link to Settings. The selected league also sets the
default value format, because a redraft league must not open in a dynasty
format.

**Trades in the tab.** Until step 7, the tab reads the public trades file and
shows only the rows of the selected league. Old rows have no league id. They
all come from the current league [M, from the code comment], so they appear
there.

**Time to the first data:** up to 24 hours, because the values job is daily.
The tab and the Settings card must say so.

**Rejected: write each league to the public `report/` prefix.** It is the
smallest change, but it publishes the league and the team names of each user.
Sleeper serves that data to anyone with the league id, but a public list of our
users' leagues is a different thing.

## 6. The jobs that change

| Job | Change |
|---|---|
| `football-values` | Yes, first. It meets the acceptance condition of the bead. |
| `football-trades` | Yes, after the tab. |
| `football-pickups` | Yes, last. It has the largest state change. |
| `football-offers` | **No. It stays with the operator.** |

**`football-offers` cannot work for another user.** It uses one private token.
The token gives full access to one Sleeper account for about one year [M, from
the 2026-09-22 design]. Offers for another user would need the token of that
user in our store. This design does not recommend that.

**Safety rule:** no code may select offer recipients from a stored membership.
The second account in production has the operator's Sleeper user id [M]. Such
code would send the operator's private offers to it. Add a test that
`cmd/football_offers.go` does not read memberships.

For the trades and the pickups, the operator's leagues are the union of the
discovery from `SLEEPER_USER_ID` and the stored leagues. The other users have
only their stored leagues.

## 7. Migration

1. The values job reads the union of the current league (the constant) and the
   stored leagues. The current league is thus captured if the directory is
   empty or not available.
2. The job writes the current league to the same keys as today.
3. The public files stay until the tab uses the new routes.
4. **Before `football-trades` reads leagues of other users, the public trades
   file must contain only the operator's leagues.** The renderer copies the
   full log today [M]. Without this step, the leagues of other users become
   public.

**Removal of `SLEEPER_LEAGUE_ID`.** It is an ECS secret on the shared task
definition [M]. ECS reads it at each task start.

> **WARNING:** Remove the reference from `infra/infra.go` and deploy first.
> Delete the SSM parameter after that. If the parameter goes first, all jobs on
> that task definition fail to start, the lineup job included.

Keep the SSM parameter for one week after the deploy. A rollback then works.
`SLEEPER_USER_ID` stays, because the offers job needs it.

**New season.** A stored league id stops working when Sleeper makes the new one.
For each stored league with status `complete`, the job reads the leagues of the
stored Sleeper user id, for the seasons that `discoverySeasons` gives. It looks
for a league whose
`previous_league_id` is the stored id. If it finds one, it captures that league
and changes the stored id, with the conditional write that the user record
already has. If it finds none, it captures the old league again, because
dynasty values also change in the off-season. With an empty `TeamID` there is
no search, and the user must add the new league. The alert jobs skip `complete`
leagues, as today [M]. Sleeper already accepts new 2027 leagues
(`league_create_season` is 2027), but none of the six is renewed [M].

**When a user removes a league or is deleted,** the next run does not read that
league if no other user has it. The stored league data stays. It has Sleeper
team names and no account data. If the user adds the league again, the alerts
are off again.

## 8. Steps

Each step is one pull request. Each merge deploys to production.

| # | Pull request | Risk | Test without a second real user |
|---|---|---|---|
| 1 | Store: the `league=` segment, `league_id` on the rows, the constant and the chain rule. No behavior change. | Low. A wrong prefix would stop the current series. | Yes. Unit tests on the keys. After the deploy, the new partition is below the old prefix. |
| 2 | `football-values` reads the directory, loops over the leagues, and writes the private standings. `POST /v1/memberships` accepts only digits in the Sleeper `league_id`, and in `team_id` if it is not empty. | Medium. The job has more ways to fail. The current league runs first. | Yes. The operator's six leagues are sufficient. |
| 3 | API: the standings route and the Lambda grant. | Low. A new route. | Yes. Fake users in unit tests for 200, 400, 403 and 404. |
| 4 | Dashboard: selector, standings from the new route, new text on the Settings card. **The acceptance condition is met here.** | Medium. The tab depends on the new data. Merge it one day after step 2. | Yes. Local dashboard with live data. |
| 5 | New season: find the new league id and store it. | Medium. It writes to user records. | In part. Unit tests with the real 2025 to 2026 chains. The real change occurs in 2027. |
| 6 | Remove `SLEEPER_LEAGUE_ID` from the code and the task definition. Then, by hand, the SSM parameter. | **High if the order is wrong.** See the warning. | Yes. `cdk synth` must not name the parameter. |
| 7 | Trades: the operator filter on the public file first, then the alert switch and its route, one dispatcher and one marker key for each user, and the private trades view and route. | **High.** It sends to real persons. A fault gives duplicates or old alerts. | In part. A test with two fake users in one league. The second production account can confirm the delivery. |
| 8 | Pickups: one baseline for each league, then delivery for each user. | **High.** A wrong first baseline gives a large digest or loses events. | In part. A test that copies the current object. A dry-run must report the same items as the old code. |
| 9 | Remove the public `football.json` and `football-trades.json`. | Low. It cannot be undone for a reader of those URLs. | Yes. |

Steps 1 to 4 are in sequence. Step 5 and step 6 need step 2. Step 7 needs step
4. Step 8 needs step 7. Step 9 needs steps 4 and 7.

Do step 5 before the operator's leagues roll over. This can start in January
2027 [A]. Until then, the current league needs no change.

Step 1 touches `layout.go`, and step 3 touches the API configuration. Another
session changes `internal/lineupapi/infra.go`. No step here touches that file.

## Decisions

The user approved each recommendation on 2026-12-17.

| # | Question | Recommendation |
|---|---|---|
| D1 | Do other users get trade and pickup alerts, or only the Football tab? | Yes, alerts also, with steps 7 and 8. If no, stop after step 6 and do step 9 with a private trades view. |
| D2 | Do the alerts start on when a user adds a league, or must the user switch them on? | Off until the user switches them on, for each league. The card in Settings promises only a record today [M], and the operator's six leagues gave 1 to 6 pickup digests each day in the last 21 runs, 4.2 on average [M]. The operator's alerts stay on. |
| D3 | Can the public football files go away? | Yes, in step 9. |
| D4 | Is a wait of up to 24 hours for the first standings acceptable? | Yes. A run at the time of the add is possible later. Members cannot start the football jobs today [M], so it needs a new limited route, and each add would start a paid task. |

## Left to the builder

- The name of the route for the switch from D2. The model is
  `POST /v1/memberships/fantrax/{leagueID}/preferences`.
- The names of the new `layout` artifacts and their `MaxAge`.
- The text of the messages.

## Not verified

- The value of `SLEEPER_LEAGUE_ID` in SSM. It is a secret parameter, and this
  work did not read it. **Step 1 must confirm that it equals the constant.**
- Who owns the second account.
- Sleeper's behavior when a commissioner deletes a league that is in a chain.
- If the iOS app sends a `team_id` with digits when it adds a Sleeper league.
- The run time for more than six leagues.
- No test and no lint ran, because this work changes no code.
