package opsalert

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// The commits of the incident behind rosterbot-m20x: GitHub lost the webhook
// for 9aef8a5, and 8e3c050 replaced it as the head of main 47 minutes later.
const (
	shaLost = "9aef8a5000000000000000000000000000000001"
	shaNext = "8e3c050000000000000000000000000000000002"
)

const (
	testGrace  = 30 * time.Minute
	testWindow = 24 * time.Hour
)

func superseded(sha, by string, ago time.Duration) Superseded {
	return Superseded{SHA: sha, By: by, At: driftNow.Add(-ago)}
}

func builtSet(shas ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range shas {
		m[s] = true
	}
	return m
}

func TestCheckDropped(t *testing.T) {
	cases := []struct {
		name       string
		pushes     []Superseded
		built      map[string]bool
		wantLost   []string
		wantJudged int
	}{
		{
			// The whole gap: the later build contains the commit and hides the
			// lost trigger, so it must not confirm it.
			name:       "only the later commit built",
			pushes:     []Superseded{superseded(shaLost, shaNext, time.Hour)},
			built:      builtSet(shaNext),
			wantLost:   []string{shaLost},
			wantJudged: 1,
		},
		{
			name:       "the commit has its own build",
			pushes:     []Superseded{superseded(shaLost, shaNext, time.Hour)},
			built:      builtSet(shaLost, shaNext),
			wantJudged: 1,
		},
		{
			name:   "younger than grace is not judged yet",
			pushes: []Superseded{superseded(shaLost, shaNext, 29*time.Minute)},
			built:  builtSet(shaNext),
		},
		{
			name:       "exactly at grace is judged",
			pushes:     []Superseded{superseded(shaLost, shaNext, testGrace)},
			built:      builtSet(shaNext),
			wantLost:   []string{shaLost},
			wantJudged: 1,
		},
		{
			name:   "older than the window is not judged",
			pushes: []Superseded{superseded(shaLost, shaNext, testWindow+time.Second)},
			built:  builtSet(shaNext),
		},
		{
			name:   "a branch creation has no previous head",
			pushes: []Superseded{superseded(strings.Repeat("0", 40), shaNext, time.Hour)},
			built:  builtSet(shaNext),
		},
		{
			// The input order is GitHub's, and nothing may depend on it: the
			// token is the newest lost push.
			name: "newest lost push is first whatever the input order",
			pushes: []Superseded{
				superseded(shaLost, shaNext, 3*time.Hour),
				superseded(shaNext, shaHead, time.Hour),
				superseded(shaHead, shaBuilt, 2*time.Hour),
			},
			built:      builtSet(shaHead, shaBuilt),
			wantLost:   []string{shaNext, shaLost},
			wantJudged: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, judged := CheckDropped(tc.pushes, tc.built, testGrace, testWindow, driftNow)
			if judged != tc.wantJudged {
				t.Errorf("judged = %d, want %d", judged, tc.wantJudged)
			}
			var got []string
			for _, p := range d.Pushes {
				got = append(got, p.SHA)
			}
			if strings.Join(got, ",") != strings.Join(tc.wantLost, ",") {
				t.Errorf("lost = %v, want %v", got, tc.wantLost)
			}
		})
	}
}

func TestDropped_NeedsAlert(t *testing.T) {
	older := Dropped{Pushes: []Superseded{superseded(shaLost, shaNext, 3*time.Hour)}}
	newer := Dropped{Pushes: []Superseded{superseded(shaNext, shaHead, time.Hour)}}

	cases := []struct {
		name string
		d    Dropped
		prev string
		want bool
	}{
		{"no marker", older, "", true},
		{"the same lost push", older, older.AlertToken(), false},
		{"a later lost push", newer, older.AlertToken(), true},
		// The operator builds the newer commit by hand after the alert, so the
		// newest commit still lost is an older one that alert already named.
		{"an older lost push after a repair", older, newer.AlertToken(), false},
		// Noise, never silence: a body this code cannot read must not mute it.
		{"a malformed marker", older, "not-a-token", true},
		{"nothing lost", Dropped{}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.d.NeedsAlert(tc.prev); got != tc.want {
				t.Errorf("NeedsAlert(%q) = %v, want %v", tc.prev, got, tc.want)
			}
		})
	}
}

func TestFormatDropped(t *testing.T) {
	one := Dropped{Pushes: []Superseded{superseded(shaLost, shaNext, time.Hour)}}

	title, body := FormatDropped(one, shaHead, shaHead)
	if title != "Rosterbot push was never built" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{"9aef8a5", "17:00Z", "8e3c050", "Production is current (bb1cc1e)", "Do not build the old commit", "webhook deliveries"} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q must contain %q", body, want)
		}
	}

	// The head can be inside its grace period, with its own build not finished.
	// The text must not then claim that production is current.
	_, body = FormatDropped(one, shaHead, shaBuilt)
	if strings.Contains(body, "Production is current") {
		t.Errorf("body %q claims production is current while the head is unbuilt", body)
	}
	if !strings.Contains(body, "134f326") {
		t.Errorf("body %q must name the last build", body)
	}
}

// Pushover cuts a body at 1024 characters, and the instruction is at the end.
func TestFormatDropped_ManyPushesStayInsideOneMessage(t *testing.T) {
	var d Dropped
	for i := 0; i < 40; i++ {
		d.Pushes = append(d.Pushes, superseded(shaLost, shaNext, time.Duration(i+31)*time.Minute))
	}
	title, body := FormatDropped(d, shaHead, shaHead)
	if title != "Rosterbot: 40 pushes were never built" {
		t.Errorf("title = %q", title)
	}
	if len(body) > 1024 {
		t.Errorf("body is %d bytes, want at most 1024", len(body))
	}
	if !strings.Contains(body, "35 more") || !strings.Contains(body, "webhook deliveries") {
		t.Errorf("body %q must count the pushes it leaves out and keep the instruction", body)
	}
}

// One key for each finding. The shared key would be wrong here: a readable
// head clears the DriftBlind marker on every tick.
func TestDropped_MarkerKeysAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range []string{
		Drift{}.MarkerKey(), DriftDark{}.MarkerKey(), DriftBlind{}.MarkerKey(),
		Dropped{}.MarkerKey(), DroppedBlind{}.MarkerKey(),
	} {
		if seen[k] {
			t.Errorf("marker key %q is used by two findings", k)
		}
		seen[k] = true
	}
}

func TestFormatDroppedBlind_NamesTheRepoAndTheError(t *testing.T) {
	title, body := FormatDroppedBlind("o/r", errors.New("github 403 Forbidden"))
	if title == "" || !strings.Contains(body, "o/r") || !strings.Contains(body, "403 Forbidden") {
		t.Errorf("title %q body %q must name the repository and the error", title, body)
	}
}
