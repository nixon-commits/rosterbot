package opsalert

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Check compares only the CURRENT head of main with the newest build, so it
// cannot see a push whose build was lost when a later push built: the later
// build makes the head current and the check reads healthy (rosterbot-m20x).
// CheckDropped judges the commits that Check cannot see, which are the ones
// that WERE the head of main and that a later push superseded.
//
// The rule is "confirmed built": a commit is confirmed when CodeBuild holds a
// build record for that commit. Any status confirms it, because a failed build
// proves that the trigger worked and BuildNotifyRule already reported the
// failure. Any initiator confirms it, because a person who started the build by
// hand already knew. A LATER build that contains the commit does not confirm
// it: that build is exactly what hides the lost trigger.
//
// A commit superseded in seconds gets no exception. CodeBuild receives one
// webhook for each push and does not merge them: in 100 pushes measured on
// 2026-12-15, the shortest gap was 4 seconds and both commits had a build.

// Superseded is one commit that was the head of main until a later push.
type Superseded struct {
	SHA string    // the commit that was the head
	By  string    // the commit that replaced it
	At  time.Time // when the replacement arrived
}

// Dropped is the finding that one or more superseded commits have no build
// record. Pushes is newest first.
//
// It does not say that production is behind. It says that the build trigger
// lost a push, and the next push that it loses can be the last one of the day.
type Dropped struct {
	Pushes []Superseded
}

// zeroSHA is the `before` value of a branch creation: no commit at all.
const zeroSHA = "0000000000000000000000000000000000000000"

// CheckDropped returns the superseded commits that have no entry in built, and
// the number of commits that it judged.
//
// It judges a commit only when the push that superseded it is at least grace
// old and at most window old. grace lets a build record appear. window bounds
// the duplicates when the marker store is broken: one alert for each tick, for
// as long as the push is in the window, and not for ever.
//
// The caller reports the judged count on each tick, because the usual answer is
// silence and "nothing lost" differs from "nothing looked at".
func CheckDropped(pushes []Superseded, built map[string]bool, grace, window time.Duration, now time.Time) (d Dropped, judged int) {
	for _, p := range pushes {
		age := now.Sub(p.At)
		if p.SHA == zeroSHA || age < grace || age > window {
			continue
		}
		judged++
		if !built[p.SHA] {
			d.Pushes = append(d.Pushes, p)
		}
	}
	sort.SliceStable(d.Pushes, func(i, j int) bool { return d.Pushes[i].At.After(d.Pushes[j].At) })
	return d, judged
}

// MarkerKey names the dropped-push marker. One key and not one for each commit,
// so that the token decides what is news: see NeedsAlert.
func (Dropped) MarkerKey() string { return "builddrift-dropped" }

// AlertToken is what an alert records: the time and the commit of the newest
// lost push. Only the time is compared; the commit is for the operator who
// reads the marker.
func (d Dropped) AlertToken() string {
	if len(d.Pushes) == 0 {
		return ""
	}
	return d.Pushes[0].At.UTC().Format(time.RFC3339) + " " + d.Pushes[0].SHA
}

// NeedsAlert reports whether the finding holds a lost push later than the one
// that prev recorded.
//
// Later, and not different: when a person builds the newest lost commit by hand
// after the alert, an older lost commit becomes the newest one left. The first
// alert already named it, so it is not news.
//
// An empty or unreadable prev means alert. A marker that this code cannot parse
// must cost a duplicate and never silence.
func (d Dropped) NeedsAlert(prev string) bool {
	if len(d.Pushes) == 0 {
		return false
	}
	stamp, _, _ := strings.Cut(prev, " ")
	last, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return true
	}
	return d.Pushes[0].At.After(last)
}

// droppedListed bounds the commits that one alert names, so that the
// instruction at the end stays inside Pushover's 1024 characters.
const droppedListed = 5

// FormatDropped renders the Pushover title and body. headSHA and builtSHA say
// whether production is current. The head can still be inside its own grace
// period with no build, and then the text must not claim that it is.
func FormatDropped(d Dropped, headSHA, builtSHA string) (title, body string) {
	title = "Rosterbot push was never built"
	if n := len(d.Pushes); n > 1 {
		title = fmt.Sprintf("Rosterbot: %d pushes were never built", n)
	}
	var b strings.Builder
	b.WriteString("⚠️ CodeBuild has no build for a commit that reached main: ")
	for i, p := range d.Pushes {
		if i == droppedListed {
			fmt.Fprintf(&b, "; and %d more", len(d.Pushes)-droppedListed)
			break
		}
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s (superseded at %s by %s)",
			ShortSHA(p.SHA), p.At.UTC().Format("15:04Z"), ShortSHA(p.By))
	}
	switch {
	case headSHA == builtSHA:
		fmt.Fprintf(&b, ". Production is current (%s).", ShortSHA(headSHA))
	case builtSHA == "":
		fmt.Fprintf(&b, ". Main is at %s, with no successful build on record.", ShortSHA(headSHA))
	default:
		fmt.Fprintf(&b, ". Main is at %s, last built %s.", ShortSHA(headSHA), ShortSHA(builtSHA))
	}
	// A build deploys what it builds, so a "repair" of the lost commit would
	// replace newer code in production with older code.
	b.WriteString(" The build trigger lost a push: check the GitHub webhook deliveries." +
		" Do not build the old commit, because that deploys old code.")
	return title, b.String()
}

// DroppedBlind is DriftBlind for the push list: the head of main was readable
// and the activity list was not, so no superseded commit could be judged.
//
// It shares the tokens and the once-per-outage rule of DriftBlind and has its
// OWN marker. A shared marker would be cleared by the readable head on each
// tick, and one outage would then alert twelve times a day.
type DroppedBlind struct{ DriftBlind }

// MarkerKey names the marker for an unreadable push list.
func (DroppedBlind) MarkerKey() string { return "builddrift-activity" }

// FormatDroppedBlind renders the Pushover title and body for an unreadable push
// list. It states what still works, because the head check is not affected.
func FormatDroppedBlind(repo string, err error) (title, body string) {
	title = "Rosterbot deploy check cannot read pushes"
	body = fmt.Sprintf("⚠️ OpsNotify could not read the pushes to %s main from GitHub: %v. "+
		"The check of the current head still works. A push that loses its build and is then "+
		"superseded is not reported until this read works. The next good tick clears this.", repo, err)
	return title, body
}
