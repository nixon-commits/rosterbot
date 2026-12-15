package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/nixon-commits/rosterbot/internal/opsalert"
)

// The commits of the incident behind rosterbot-m20x. GitHub lost the webhook
// for dLost AND omitted that push from its own activity list. The only trace is
// the `before` value of the next push.
const (
	dLost = "9aef8a5000000000000000000000000000000001"
	dNext = "8e3c050000000000000000000000000000000002"
)

// push is one activity entry, in the shape that GitHub returns.
type push struct {
	before, after string
	ago           time.Duration
}

// withActivity answers the head read and the activity read separately. A nil
// activityErr serves pushes; withGitHub alone serves a list with one old push.
func withActivity(t *testing.T, head string, headAgo time.Duration, activityErr error, pushes ...push) {
	t.Helper()
	withGitHub(t, head, headAgo, nil)
	headGet := httpGet
	httpGet = func(ctx context.Context, url string) ([]byte, error) {
		if !strings.Contains(url, "/activity") {
			return headGet(ctx, url)
		}
		if activityErr != nil {
			return nil, activityErr
		}
		return activityBody(pushes...), nil
	}
}

func activityBody(pushes ...push) []byte {
	out := []map[string]string{}
	for _, p := range pushes {
		out = append(out, map[string]string{
			"before": p.before, "after": p.after, "ref": "refs/heads/main",
			"timestamp":     driftNow.Add(-p.ago).Format(time.RFC3339),
			"activity_type": "pr_merge",
		})
	}
	b, _ := json.Marshal(out)
	return b
}

func buildsOf(bs ...cbtypes.Build) *fakeBuilds {
	f := &fakeBuilds{builds: bs}
	for range bs {
		f.ids = append(f.ids, "b")
	}
	return f
}

func tick(t *testing.T) {
	t.Helper()
	if err := handleDrift(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The incident: the activity list holds no entry whose `after` is dLost.
func TestHandleDrift_AlertsOnceOnASupersededPushThatNeverBuilt(t *testing.T) {
	freezeClock(t, driftNow)
	got := capture(t)
	fakeMarkers(t)
	withDriftEnv(t, buildsOf(build(dNext, time.Hour, cbtypes.StatusTypeSucceeded)))
	withActivity(t, dNext, time.Hour, nil, push{dLost, dNext, time.Hour})

	tick(t)
	tick(t)

	if len(*got) != 1 {
		t.Fatalf("got %d sends, want 1 for one lost push: %v", len(*got), *got)
	}
	if !strings.Contains((*got)[0], "9aef8a5") {
		t.Errorf("alert %q must name the lost commit", (*got)[0])
	}
}

// Every way that a build record confirms its own commit.
func TestHandleDrift_ABuildRecordOfAnyKindConfirmsTheCommit(t *testing.T) {
	requested := dLost
	at := driftNow.Add(-2 * time.Hour)
	person := "jnixon-admin"
	byHand := build(dLost, 2*time.Hour, cbtypes.StatusTypeSucceeded)
	byHand.Initiator = &person

	cases := map[string]cbtypes.Build{
		"succeeded":   build(dLost, 2*time.Hour, cbtypes.StatusTypeSucceeded),
		"failed":      build(dLost, 2*time.Hour, cbtypes.StatusTypeFailed),
		"in progress": build(dLost, 2*time.Hour, cbtypes.StatusTypeInProgress),
		"by hand":     byHand,
		// A STOPPED build carries no resolvedSourceVersion (measured 2026-08-20),
		// only the commit that it was asked for.
		"stopped, requested version only": {
			BuildStatus: cbtypes.StatusTypeStopped, SourceVersion: &requested, StartTime: &at,
		},
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			freezeClock(t, driftNow)
			got := capture(t)
			fakeMarkers(t)
			withDriftEnv(t, buildsOf(b, build(dNext, time.Hour, cbtypes.StatusTypeSucceeded)))
			withActivity(t, dNext, time.Hour, nil, push{dLost, dNext, time.Hour})

			tick(t)
			if len(*got) != 0 {
				t.Errorf("got %v, want silence", *got)
			}
		})
	}
}

// A hand build of a lost commit after a later deploy puts OLD code into
// production. The commit is then confirmed, and Drift must report the rollback.
func TestHandleDrift_AHandBuildOfASupersededCommitIsDrift(t *testing.T) {
	freezeClock(t, driftNow)
	got := capture(t)
	fakeMarkers(t)
	withDriftEnv(t, buildsOf(
		build(dNext, time.Hour, cbtypes.StatusTypeSucceeded),
		build(dLost, time.Minute, cbtypes.StatusTypeSucceeded)))
	withActivity(t, dNext, time.Hour, nil, push{dLost, dNext, time.Hour})

	tick(t)
	if len(*got) != 1 || !strings.Contains((*got)[0], "behind main") {
		t.Errorf("got %v, want the drift alert only", *got)
	}
}

// Two merges four seconds apart each get a webhook and a build. Superseded in
// seconds is therefore not an excuse, in either direction.
func TestHandleDrift_ACommitSupersededInSecondsNeedsItsOwnBuild(t *testing.T) {
	pushes := []push{
		{dLost, dNext, 2 * time.Hour},
		{dBuilt, dLost, 2*time.Hour + 4*time.Second},
	}
	both := buildsOf(
		build(dNext, 2*time.Hour, cbtypes.StatusTypeSucceeded),
		build(dLost, 2*time.Hour, cbtypes.StatusTypeSucceeded),
		build(dBuilt, 3*time.Hour, cbtypes.StatusTypeSucceeded),
	)
	lost := buildsOf(
		build(dNext, 2*time.Hour, cbtypes.StatusTypeSucceeded),
		build(dBuilt, 3*time.Hour, cbtypes.StatusTypeSucceeded),
	)
	for name, tc := range map[string]struct {
		builds *fakeBuilds
		want   int
	}{"each built": {both, 0}, "the first was lost": {lost, 1}} {
		t.Run(name, func(t *testing.T) {
			freezeClock(t, driftNow)
			got := capture(t)
			fakeMarkers(t)
			withDriftEnv(t, tc.builds)
			withActivity(t, dNext, 2*time.Hour, nil, pushes...)

			tick(t)
			if len(*got) != tc.want {
				t.Errorf("got %d sends, want %d: %v", len(*got), tc.want, *got)
			}
		})
	}
}

// While the head itself is unbuilt, Drift owns the outage. The recovery tick
// then names the commits that the outage lost.
func TestHandleDrift_DroppedWaitsUntilTheDriftEnds(t *testing.T) {
	freezeClock(t, driftNow)
	got := capture(t)
	fakeMarkers(t)
	old := build(dBuilt, 5*time.Hour, cbtypes.StatusTypeSucceeded)
	pushes := []push{{dLost, dNext, time.Hour}, {dBuilt, dLost, 2 * time.Hour}}
	withActivity(t, dNext, time.Hour, nil, pushes...)

	withDriftEnv(t, buildsOf(old))
	tick(t)
	if len(*got) != 1 || !strings.Contains((*got)[0], "behind main") {
		t.Fatalf("want only the drift alert during the outage, got %v", *got)
	}

	withDriftEnv(t, buildsOf(old, build(dNext, time.Minute, cbtypes.StatusTypeSucceeded)))
	tick(t)
	if len(*got) != 2 || !strings.Contains((*got)[1], "9aef8a5") {
		t.Fatalf("want one alert that names the lost commit after recovery, got %v", *got)
	}
}

// A second lost push is news. A repair of it is not: the older commit that is
// then the newest one lost was already reported.
func TestHandleDrift_ASecondLostPushAlertsAndARepairDoesNot(t *testing.T) {
	freezeClock(t, driftNow)
	got := capture(t)
	fakeMarkers(t)
	head := build(dHead, 40*time.Minute, cbtypes.StatusTypeSucceeded)
	next := build(dNext, 3*time.Hour, cbtypes.StatusTypeSucceeded)
	first := push{dLost, dNext, 3 * time.Hour}

	withDriftEnv(t, buildsOf(next))
	withActivity(t, dNext, 3*time.Hour, nil, first)
	tick(t)

	const second = "cccccccc00000000000000000000000000000003"
	pushes := []push{{second, dHead, 40 * time.Minute}, {dNext, second, time.Hour}, first}
	withDriftEnv(t, buildsOf(head, next))
	withActivity(t, dHead, 40*time.Minute, nil, pushes...)
	tick(t)
	if len(*got) != 2 {
		t.Fatalf("got %d sends, want 2 for two lost pushes: %v", len(*got), *got)
	}

	// The operator builds the lost commit, which deploys old code, and then
	// builds the head again.
	withDriftEnv(t, buildsOf(head, next,
		build(second, 20*time.Minute, cbtypes.StatusTypeSucceeded),
		build(dHead, 10*time.Minute, cbtypes.StatusTypeSucceeded)))
	tick(t)
	if len(*got) != 2 {
		t.Fatalf("a hand build caused alert %v for a push already reported", (*got)[2:])
	}
}

// The marker rule of this package: a failure costs a duplicate, never silence.
func TestHandleDrift_DroppedMarkerFailureDuplicatesAndNeverSilences(t *testing.T) {
	for name, blob := range map[string]errBlob{
		"read fails":  {readErr: errors.New("denied")},
		"write fails": {writeErr: errors.New("denied")},
	} {
		t.Run(name, func(t *testing.T) {
			freezeClock(t, driftNow)
			got := capture(t)
			prev := markers
			markers = &markerStore{blob: blob}
			t.Cleanup(func() { markers = prev })
			withDriftEnv(t, buildsOf(build(dNext, time.Hour, cbtypes.StatusTypeSucceeded)))
			withActivity(t, dNext, time.Hour, nil, push{dLost, dNext, time.Hour})

			tick(t)
			tick(t)
			if len(*got) != 2 {
				t.Errorf("got %d sends in 2 ticks, want 2: %v", len(*got), *got)
			}
		})
	}
}

// send, then mark: a failed send must leave no marker, or the alert is lost.
func TestHandleDrift_AFailedDroppedSendLeavesNoMarker(t *testing.T) {
	freezeClock(t, driftNow)
	fakeMarkers(t)
	prev := send
	send = func(context.Context, string, string) error { return errors.New("pushover down") }
	t.Cleanup(func() { send = prev })
	withDriftEnv(t, buildsOf(build(dNext, time.Hour, cbtypes.StatusTypeSucceeded)))
	withActivity(t, dNext, time.Hour, nil, push{dLost, dNext, time.Hour})

	if err := handleDrift(context.Background()); err == nil {
		t.Error("want the send error, so that the async invoke retries it")
	}
	if tok, found := markers.token(context.Background(), opsalert.Dropped{}.MarkerKey()); found {
		t.Errorf("marker %q written after a failed send", tok)
	}
}

// The head can be readable while the activity list is not. The blind alert has
// its own marker, because a readable head clears the other one on each tick.
func TestHandleDrift_UnreadableActivityAlertsOncePerOutage(t *testing.T) {
	for name, body := range map[string]struct {
		err  error
		body string
	}{
		"refused":    {err: errors.New("github 403 Forbidden")},
		"not a list": {body: `{"message":"moved"}`},
		"empty list": {body: `[]`},
		"bad time":   {body: `[{"before":"` + dLost + `","after":"` + dNext + `","timestamp":"soon"}]`},
		"no before":  {body: `[{"after":"` + dNext + `","timestamp":"2026-08-20T17:00:00Z"}]`},
		"not JSON":   {body: `<html>`},
	} {
		t.Run(name, func(t *testing.T) {
			freezeClock(t, driftNow)
			got := capture(t)
			fakeMarkers(t)
			withDriftEnv(t, buildsOf(build(dNext, time.Hour, cbtypes.StatusTypeSucceeded)))
			broken := func() {
				withActivity(t, dNext, time.Hour, body.err)
				if body.err == nil {
					inner := httpGet
					httpGet = func(ctx context.Context, url string) ([]byte, error) {
						if strings.Contains(url, "/activity") {
							return []byte(body.body), nil
						}
						return inner(ctx, url)
					}
				}
			}

			broken()
			tick(t)
			tick(t)
			if len(*got) != 1 {
				t.Fatalf("got %d sends, want 1 for one outage: %v", len(*got), *got)
			}

			withActivity(t, dNext, time.Hour, nil, push{dNext, dNext, time.Hour})
			tick(t)
			if len(*got) != 1 {
				t.Fatalf("recovery must not send: %v", *got)
			}

			broken()
			tick(t)
			if len(*got) != 2 {
				t.Fatalf("got %d sends, want 2: a second outage is news", len(*got))
			}
		})
	}
}

// Silence is the normal output of this check, so each tick must say what it
// looked at. Zero pushes and zero lost pushes are different answers.
func TestHandleDrift_LogsWhatItJudgedOnAQuietTick(t *testing.T) {
	freezeClock(t, driftNow)
	capture(t)
	fakeMarkers(t)
	logs := captureLogs(t)
	withDriftEnv(t, buildsOf(
		build(dNext, time.Hour, cbtypes.StatusTypeSucceeded),
		build(dLost, 2*time.Hour, cbtypes.StatusTypeSucceeded)))
	withActivity(t, dNext, time.Hour, nil, push{dLost, dNext, time.Hour})

	tick(t)
	if want := "1 superseded pushes in 24h, 0 without a build"; !strings.Contains(logs.String(), want) {
		t.Errorf("logs %q must contain %q", logs.String(), want)
	}
}

// The query is the contract with GitHub: another branch's pushes never build.
func TestSupersededPushes_AsksForMainOnly(t *testing.T) {
	prev := httpGet
	var asked string
	httpGet = func(_ context.Context, url string) ([]byte, error) {
		asked = url
		return activityBody(push{dLost, dNext, time.Hour}), nil
	}
	t.Cleanup(func() { httpGet = prev })

	got, err := supersededPushes(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://api.github.com/repos/o/r/activity?ref=refs/heads/main&per_page=100"; asked != want {
		t.Errorf("asked %s, want %s", asked, want)
	}
	if len(got) != 1 || got[0].SHA != dLost || got[0].By != dNext || !got[0].At.Equal(driftNow.Add(-time.Hour)) {
		t.Errorf("got %+v", got)
	}
}
