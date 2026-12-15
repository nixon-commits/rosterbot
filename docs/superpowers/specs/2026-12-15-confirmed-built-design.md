# Confirmed built: find a push that never reached CodeBuild (rosterbot-m20x)

Status: approved by the operator on 2026-12-15 (a build started by hand confirms a commit), and built.

## The gap

`handleDrift` runs every two hours and compares the current head of `main` with the newest
successful build. It cannot see a commit that lost its build if a later merge builds first. The
later build makes the head current, and the check reads healthy.

The bead proposes to save the last observed head between ticks. The measured history shows that
this is too weak: of the last 100 pushes to `main`, only 48 were the head at a drift tick. A check
that only remembers what it saw cannot judge the other 52.

## Definition

**A commit is confirmed built when CodeBuild holds a build record for that commit.** The status of
the build and the person who started it do not matter.

| Case | Confirmed | Reason |
|---|---|---|
| A build succeeded | Yes | The ordinary case |
| A build failed | Yes | The trigger worked, and `BuildNotifyRule` already sent that failure |
| A build is in progress | Yes | The trigger worked, and `BuildNotifyRule` reports the result |
| A person started the build by hand | Yes | The operator already knew, and repaired it |
| Only a later commit built | **No** | This is the gap. The later build hides the lost trigger |
| An inner commit of a push with many commits | Not judged | CodeBuild builds the tip of a push only |

### A commit that a later merge supersedes in seconds

It must have its own build record. A later build that contains the commit does not confirm it.

This rule is safe because CodeBuild receives one webhook for each push and does not merge them.
In the measured history, the shortest times between two pushes were 4, 9, 12, 13, 19 and 20
seconds, and each of those commits has its own build. The median time from push to build start
was 2.6 seconds.

The alert text must say that production is not behind, because the later build did deploy the
commit. The finding is about the trigger: it lost a push, and the next loss can be the last push
of the day.

## Data source

`GET /repos/{owner}/{repo}/activity?ref=refs/heads/main` lists each push with `before`, `after` and
a time. **The check reads `before`, not `after`.**

The incident that caused this bead shows why. GitHub lost the webhook for `9aef8a5` and also
omitted that push from its own activity list. The next entry (`8e3c050`) still names `9aef8a5` as
its `before` value. A check that reads `after` is blind to the exact failure that it must find.

`before` also gives the correct set with no more work: each `before` value is a commit that was
the head of `main` and that a later push superseded. The current head stays with `Check`, so the
two findings do not overlap.

No head is saved between ticks. The activity list already holds that history.

## Rule

On each drift tick, after the current checks:

1. Read the activity list and the newest 100 builds (the same read that `Check` uses now).
2. Keep the entries from the last 24 hours that are older than `driftGrace` (30 minutes).
3. For each entry, look for a build record with `before` as its resolved or requested commit.
4. If one or more commits have no record, that is a `Dropped` finding.
5. If `Check` reports drift on the same tick, do not judge `Dropped`. The trigger is still broken,
   and `Drift` already reports it. When the head builds again, one alert names all lost commits.

## Alert and marker

- `opsalert.Dropped`, with its own marker key `builddrift-dropped`. This is the `DriftBlind` pattern.
- The order is check, send, mark. A failed read or write of the marker causes a duplicate alert,
  never silence. The 24-hour window limits duplicates to 12 for each lost push.
- The token is the time and commit of the newest lost push. A finding is news only if its newest
  push is later than the token. If the operator builds that commit by hand after the alert, an
  older lost commit does not cause a second alert.
- Text: `Rosterbot push was never built` / `⚠️ CodeBuild has no build for a commit that reached
  main: 9aef8a5 (superseded at 21:07Z by 8e3c050). Production is current (99d36cb). The build
  trigger lost a push: check the GitHub webhook deliveries. Do not build the old commit, because
  that deploys old code.`
- One log line prints on every tick: `drift: 6 superseded pushes in 24h, 0 without a build`.
- If the activity list cannot be read, a `DriftBlind` variant with its own marker alerts one time
  for each outage. A shared marker is wrong here, because the readable head clears it every tick.

## Replay on real history

100 pushes from 2026-08-21 to 2026-12-15 against 200 builds:

| Rule | Findings |
|---|---|
| Approved: no build record of any kind | `3f28c79` only. This is the deliberate trigger test of 2026-09-08 |
| Stricter: no build record from the webhook | Adds `e10740b` and `9aef8a5`, both built by hand |

**The approved rule stays quiet for `9aef8a5`.** Build 276 for that commit started by hand at
20:55Z, 37 minutes after the merge. The bead says that a later merge deployed it by luck. The build
record shows a manual repair before the later merge arrived. If the hand build had not occurred,
the rule would alert at the 22:35Z tick.

## Limits

- If GitHub omits two consecutive pushes, only the second commit appears as a `before` value. The
  alert still fires, but it names one commit, not two.
- The alert arrives 30 to 150 minutes after the later push.
- The production function reads without a token now: `/rosterbot/GITHUB_READ_TOKEN` does not exist
  and the repository is public. The activity endpoint answers such a read (measured 2026-12-15). If
  the repository becomes private, the token needs access to this endpoint. If the access is absent,
  the blind alert says so on the first tick.

## Changes made during the build

- An empty activity list counts as unreadable. GitHub keeps months of pushes, so an empty list
  means that the endpoint changed.
- The alert tells the operator not to build the lost commit. A build deploys what it builds, so a
  build of an old commit puts older code into production. `Drift` reports that state.
- If the head is inside its grace period and has no build, the alert gives the last built commit
  and does not say that production is current.

## Tests

The `codeBuildAPI` and `httpGet` fakes in `opsnotify/drift_test.go` cover each row of the definition
table, the 4-second case, the omitted-push case, the marker failures, the two-outage case and the
quiet tick while `Drift` is active.
