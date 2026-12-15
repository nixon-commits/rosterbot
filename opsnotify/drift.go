package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/nixon-commits/rosterbot/internal/opsalert"
)

// driftDetailType is the detail-type the CDK's scheduled rule puts on its
// constant input. Like heartbeatDetailType it is not an AWS event type, so it
// carries the "Rosterbot" prefix to mark it as ours beside the two real sources.
const driftDetailType = "Rosterbot Build Drift"

// driftGrace is how young a commit may be before an absent build is treated as
// news rather than as a build still in flight.
//
// A full build measured ~3.5-7 minutes (docker build, two pushes, cdk deploy),
// so 30 minutes clears it several times over. The asymmetry is deliberate: too
// low fires a false alert on ordinary deploys and teaches the operator to ignore
// the channel, while too high only delays a report that the 6-hourly tick would
// bound anyway.
const driftGrace = 30 * time.Minute

// droppedWindow is how far back a superseded push is judged. The rule runs
// every two hours, so 24 hours gives each push many chances to be seen. It also
// bounds the duplicates if the marker store fails: 12 alerts for one lost push.
const droppedWindow = 24 * time.Hour

// Environment carrying the two coordinates the check needs. Both are set by the
// CDK from the SAME literals that declare the webhook source and the project, so
// the checker cannot disagree with the thing it is checking — the JOB_SCHEDULES
// principle applied one rule over.
const (
	repoEnv    = "GITHUB_REPO"   // "owner/name"
	projectEnv = "BUILD_PROJECT" // CodeBuild project name
)

// builds is the CodeBuild reader, nil until main wires it. Nil disables the
// drift check rather than failing the Lambda: the failure and crash paths are
// the load-bearing ones and must not go down with this.
var builds codeBuildAPI

// codeBuildAPI is the slice of the CodeBuild client this needs, named so tests
// substitute a double instead of reaching AWS.
type codeBuildAPI interface {
	ListBuildsForProject(ctx context.Context, in *codebuild.ListBuildsForProjectInput, opts ...func(*codebuild.Options)) (*codebuild.ListBuildsForProjectOutput, error)
	BatchGetBuilds(ctx context.Context, in *codebuild.BatchGetBuildsInput, opts ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error)
}

// githubToken authenticates the head read. Set once at cold start from the SSM
// parameter named by GITHUB_TOKEN_PARAM; empty keeps the read anonymous, which
// is what a public repository needs and what makes this deployable before the
// parameter exists.
var githubToken string

// httpGet is the HTTP seam, replaced in tests so no test reaches github.com.
var httpGet = func(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "rosterbot-opsnotify")
	if githubToken != "" {
		req.Header.Set("Authorization", "Bearer "+githubToken)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// headOfMain reads the newest commit on main from the GitHub REST API.
//
// Authenticated with githubToken when one is configured — the repository is
// private, and GitHub answers an anonymous read of a private repository with
// 404, byte-identical to the repository not existing — and anonymous otherwise,
// which is what a public repository needs. The token is a fine-grained PAT with
// Contents: read on this one repository and nothing else; its expiry is the
// failure mode DriftBlind exists for. It is also the point of the check that
// this source is INDEPENDENT of AWS — asking AWS what AWS built would answer a
// different, useless question.
//
// A zero time on an unparseable date is deliberate and is handled by
// opsalert.Check as "cannot judge" rather than as the epoch.
func headOfMain(ctx context.Context, repo string) (sha string, at time.Time, err error) {
	url := "https://api.github.com/repos/" + repo + "/commits/main"
	body, err := httpGet(ctx, url)
	if err != nil {
		return "", time.Time{}, err
	}
	var out struct {
		SHA    string `json:"sha"`
		Commit struct {
			Committer struct {
				Date string `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", time.Time{}, fmt.Errorf("parse github response: %w", err)
	}
	if out.SHA == "" {
		return "", time.Time{}, fmt.Errorf("github response carried no sha")
	}
	t, perr := time.Parse(time.RFC3339, out.Commit.Committer.Date)
	if perr != nil {
		log.Printf("drift: head %s has unparseable date %q: %v",
			opsalert.ShortSHA(out.SHA), out.Commit.Committer.Date, perr)
		return out.SHA, time.Time{}, nil
	}
	return out.SHA, t, nil
}

// supersededPushes reads the commits that were the head of main until a later
// push, from GitHub's activity list.
//
// `before`, not `after`. GitHub lost the webhook for 9aef8a5 and ALSO left that
// push out of this list (2026-12-15, rosterbot-m20x). The next entry still named
// 9aef8a5 as its `before`. A check that reads `after` is blind to the very
// failure that it looks for.
//
// One page of 100 is months of history (the busiest day measured had 11 pushes),
// so a list with no entries, or an entry without its fields, means that GitHub
// changed and not that main is quiet. Both are errors, and the caller alerts.
func supersededPushes(ctx context.Context, repo string) ([]opsalert.Superseded, error) {
	body, err := httpGet(ctx, "https://api.github.com/repos/"+repo+"/activity?ref=refs/heads/main&per_page=100")
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Before    string `json:"before"`
		After     string `json:"after"`
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("parse github activity: %w", err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("github activity list is empty")
	}
	out := make([]opsalert.Superseded, 0, len(entries))
	for _, e := range entries {
		at, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			return nil, fmt.Errorf("github activity time: %w", err)
		}
		if e.Before == "" {
			return nil, fmt.Errorf("github activity entry at %s carried no before commit", e.Timestamp)
		}
		out = append(out, opsalert.Superseded{SHA: e.Before, By: e.After, At: at})
	}
	return out, nil
}

// driftBuildPage bounds how far back the check looks for a successful build.
//
// ListBuildsForProject returns ids newest-first, so one page of 100 covers the
// recent history that can possibly matter; a project whose last 100 builds all
// failed is drifting by any definition, and Check reports the empty baseline as
// a finding rather than hiding it.
const driftBuildPage = 100

// recentBuilds reads the newest builds of the project, in no promised order.
//
// An empty return with a nil error means that the project has no builds, which
// is a genuine answer. Errors are reserved for not being able to look.
func recentBuilds(ctx context.Context, project string) ([]cbtypes.Build, error) {
	if builds == nil {
		return nil, fmt.Errorf("codebuild client not configured")
	}
	ids, err := builds.ListBuildsForProject(ctx, &codebuild.ListBuildsForProjectInput{
		ProjectName: &project,
		SortOrder:   cbtypes.SortOrderTypeDescending,
	})
	if err != nil {
		return nil, fmt.Errorf("list builds: %w", err)
	}
	if len(ids.Ids) == 0 {
		return nil, nil
	}
	if len(ids.Ids) > driftBuildPage {
		ids.Ids = ids.Ids[:driftBuildPage]
	}
	// BatchGetBuilds caps at 100 ids, which driftBuildPage already respects.
	got, err := builds.BatchGetBuilds(ctx, &codebuild.BatchGetBuildsInput{Ids: ids.Ids})
	if err != nil {
		return nil, fmt.Errorf("get builds: %w", err)
	}
	return got.Builds, nil
}

// confirmedBuilt is the set of commits that have a build record of any status
// and any initiator: the "confirmed built" rule in internal/opsalert/dropped.go.
//
// sourceVersion counts beside resolvedSourceVersion because a build that stopped
// early carries only the first. A branch name in it ("main") matches no sha.
//
// One page is enough. A superseded commit is judged for 24 hours, so its build
// leaves the page only after 100 later builds in that time, and the busiest day
// measured had 11 pushes.
func confirmedBuilt(bs []cbtypes.Build) map[string]bool {
	out := map[string]bool{}
	for _, b := range bs {
		for _, v := range []*string{b.ResolvedSourceVersion, b.SourceVersion} {
			if v != nil {
				out[*v] = true
			}
		}
	}
	return out
}

// newestSuccessfulBuild returns the commit of the most recent SUCCEEDED build,
// or empty when there is none, which Check reports as a finding.
//
// resolvedSourceVersion, not sourceVersion: the latter is the ref the build was
// asked for ("main"), the former is the commit it actually resolved to, which is
// the only one comparable with a head sha.
func newestSuccessfulBuild(bs []cbtypes.Build) string {
	// BatchGetBuilds does not promise the request's order, so pick by start
	// time rather than trusting position — relying on the order would silently
	// return an OLDER successful build and under-report the drift.
	var bestSHA string
	var bestAt time.Time
	for _, b := range bs {
		if b.BuildStatus != cbtypes.StatusTypeSucceeded || b.ResolvedSourceVersion == nil {
			continue
		}
		if b.StartTime == nil {
			continue
		}
		if bestSHA == "" || b.StartTime.After(bestAt) {
			bestSHA, bestAt = *b.ResolvedSourceVersion, *b.StartTime
		}
	}
	return bestSHA
}

// blindFinding is a source that the check cannot read: DriftBlind for the head
// of main, DroppedBlind for the push list.
type blindFinding interface {
	MarkerKey() string
	AlertToken() string
	NeedsAlert(prev string) bool
}

// alertBlind reports an unreadable source once per outage. It returns nothing:
// a retry cannot help, and the alert already said what a retry would say again.
func alertBlind(ctx context.Context, b blindFinding, title, body string) {
	prev, _ := markers.token(ctx, b.MarkerKey())
	if !b.NeedsAlert(prev) {
		log.Printf("drift: already alerted under %s; staying quiet", b.MarkerKey())
		return
	}
	if err := send1(ctx, markers, alert{
		key: b.MarkerKey(), note: b.AlertToken(), title: title, body: body,
	}); err != nil {
		log.Printf("drift blind send: %v", err)
	}
}

// handleDrift asserts that main's newest commit has actually been built, and
// alerts once per outage when it has not. When the head is not a finding, it
// also asserts that each commit which was the head got its own build
// (handleDropped).
//
// An unreadable source returns nil: an async-invoke retry cannot help, and the
// next tick covers a genuinely missed one — the same reasoning as
// handleHeartbeat. Only a failed drift or dropped send returns an error, so that
// the retry sends it.
func handleDrift(ctx context.Context) error {
	repo, project := os.Getenv(repoEnv), os.Getenv(projectEnv)
	if repo == "" || project == "" {
		log.Printf("drift: %s/%s unset; check disabled", repoEnv, projectEnv)
		return nil
	}

	head, at, err := headOfMain(ctx, repo)
	if err != nil {
		// Configured, ran, could not see: a finding of its own, once per
		// outage (opsalert.DriftBlind). The head read carries a credential
		// that expires, and a private repository answers an anonymous read
		// with 404 — both leave the check blind for exactly as long as nobody
		// notices, and nobody notices silence. Still nil: a retry cannot help,
		// and the alert has already said what a retry would say again.
		log.Printf("drift: cannot read %s main: %v", repo, err)
		title, body := opsalert.FormatDriftBlind(repo, err)
		alertBlind(ctx, opsalert.DriftBlind{}, title, body)
		return nil
	}
	clearBlindMarker(ctx, opsalert.DriftBlind{}, repo+" main")
	recent, err := recentBuilds(ctx, project)
	if err != nil {
		// AWS-side blindness stays a log line, not a finding: the CodeBuild
		// reads run under the Lambda's own role, which has nothing to expire,
		// so this is a hiccup the next tick retries for free.
		log.Printf("drift: cannot read builds for %s: %v", project, err)
		return nil
	}
	built := newestSuccessfulBuild(recent)

	d, ok := opsalert.Check(opsalert.BuildState{
		HeadSHA: head, HeadTime: at, BuiltSHA: built,
	}, driftGrace, now())
	if !ok {
		log.Printf("drift: head %s, built %s — current",
			opsalert.ShortSHA(head), opsalert.ShortSHA(built))
		return handleDropped(ctx, repo, head, built, recent)
	}
	// The head itself is unbuilt, so Drift owns this outage. To judge the pushes
	// before it now would alert two times for one broken trigger. The first tick
	// after the recovery names them.
	log.Printf("drift: superseded pushes not judged while %s is unbuilt", opsalert.ShortSHA(head))

	prev, _ := markers.token(ctx, d.MarkerKey())
	if !d.NeedsAlert(prev) {
		log.Printf("drift: already alerted for baseline %s; staying quiet",
			opsalert.ShortSHA(built))
		return nil
	}
	title, body := opsalert.FormatDrift(d)
	return send1(ctx, markers, alert{
		key:   d.MarkerKey(),
		note:  d.AlertToken(),
		title: title,
		body:  body,
	})
}

// handleDropped alerts on commits that were the head of main, were superseded,
// and have no build record: a lost trigger that the later build hides from
// Check (rosterbot-m20x). One line prints on each tick, because silence is the
// usual result and would look the same as a check that does not run.
func handleDropped(ctx context.Context, repo, head, built string, recent []cbtypes.Build) error {
	pushes, err := supersededPushes(ctx, repo)
	if err != nil {
		log.Printf("drift: cannot read pushes to %s main: %v", repo, err)
		title, body := opsalert.FormatDroppedBlind(repo, err)
		alertBlind(ctx, opsalert.DroppedBlind{}, title, body)
		return nil
	}
	clearBlindMarker(ctx, opsalert.DroppedBlind{}, "pushes to "+repo+" main")

	d, judged := opsalert.CheckDropped(pushes, confirmedBuilt(recent), driftGrace, droppedWindow, now())
	log.Printf("drift: %d superseded pushes in %.0fh, %d without a build",
		judged, droppedWindow.Hours(), len(d.Pushes))
	if len(d.Pushes) == 0 {
		return nil
	}
	prev, _ := markers.token(ctx, d.MarkerKey())
	if !d.NeedsAlert(prev) {
		log.Printf("drift: already alerted for lost push %s; staying quiet",
			opsalert.ShortSHA(d.Pushes[0].SHA))
		return nil
	}
	title, body := opsalert.FormatDropped(d, head, built)
	return send1(ctx, markers, alert{
		key: d.MarkerKey(), note: d.AlertToken(), title: title, body: body,
	})
}

// clearBlindMarker overwrites a blind marker once its source is readable again,
// so the NEXT outage is news rather than being swallowed by the first alert's
// marker for the life of the bucket. Overwrite rather than delete, because the
// store has no delete — the DriftDark restore, one finding over. One extra
// marker read per source per healthy tick is the cost, twelve a day.
func clearBlindMarker(ctx context.Context, b blindFinding, source string) {
	if prev, _ := markers.token(ctx, b.MarkerKey()); prev == opsalert.DriftBlindToken {
		log.Printf("drift: %s readable again; clearing blind marker", source)
		markers.record(b.MarkerKey(), opsalert.DriftBlindClearToken)
	}
}

// handleDriftConfig asserts that the drift check is configured at all, and
// alerts once per disablement when it is not. It runs on the heartbeat tick,
// not the drift tick, and the choice is the whole mechanism (rosterbot-k2w0):
// BuildDriftRule, BUILD_PROJECT and the CodeBuild project all live under the
// same `if buildProject != nil` in infra/, so a `cdk deploy --all` without
// `-c enableBuild=true` removes CI and the rule watching for CI's absence in
// one command. handleDrift's "check disabled" log line is the right call for
// handleDrift — a rule that has been deleted fires nothing — but it leaves the
// silence total: no build on the next push to main, no rule to notice, nothing
// red anywhere. HeartbeatRule is created outside that branch, so it is the one
// scheduled path that survives the mistake.
//
// One line is logged on every tick, configured or not, for the same reason
// `il-start check:` and `mlb recency coverage:` print their zero case: a
// check whose healthy output is silence is indistinguishable from a check
// that is not running.
//
// A restore overwrites the token with the project name rather than deleting
// the marker (the store has no delete), which is what makes a SECOND
// disablement news: see opsalert.DriftDarkToken.
func handleDriftConfig(ctx context.Context) {
	d := opsalert.DriftDark{}
	project := os.Getenv(projectEnv)
	prev, _ := markers.token(ctx, d.MarkerKey())
	if project != "" {
		if prev == opsalert.DriftDarkToken {
			log.Printf("drift-config: %s restored (%s); clearing dark marker", projectEnv, project)
			markers.record(d.MarkerKey(), project)
			return
		}
		log.Printf("drift-config: %s=%s; drift check configured", projectEnv, project)
		return
	}
	if !d.NeedsAlert(prev) {
		log.Printf("drift-config: %s unset; already reported", projectEnv)
		return
	}
	title, body := opsalert.FormatDriftDark()
	if err := send1(ctx, markers, alert{
		key: d.MarkerKey(), note: d.AlertToken(), title: title, body: body,
	}); err != nil {
		log.Printf("drift-config send: %v", err)
	}
}
