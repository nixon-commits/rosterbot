package lineupapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMembershipsOut_Support(t *testing.T) {
	at := time.Date(2026, 12, 15, 19, 0, 0, 123, time.UTC)
	for name, tc := range map[string]struct {
		support    *LeagueSupport
		want, deny []string
	}{
		// "Nobody checked" must not look like "no".
		"not checked": {nil, nil, []string{"supported", "unsupported_reason", "rules_checked_at"}},
		"supported": {&LeagueSupport{Supported: true, CheckedAt: at},
			[]string{`"supported":true`, `"rules_checked_at":"2026-12-15T19:00:00Z"`}, []string{"unsupported_reason"}},
		"not supported": {&LeagueSupport{Reason: "why", CheckedAt: at},
			[]string{`"supported":false`, `"unsupported_reason":"why"`}, nil},
	} {
		b, err := json.Marshal(MembershipsOut([]Membership{{Platform: PlatformFantrax, LeagueID: "L", Support: tc.support}}))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range tc.want {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s: %s does not have %s", name, b, w)
			}
		}
		for _, w := range tc.deny {
			if strings.Contains(string(b), w) {
				t.Errorf("%s: %s has %s", name, b, w)
			}
		}
	}
}

func TestUpsertFantraxMembership_Support(t *testing.T) {
	yes := &LeagueSupport{Supported: true, CheckedAt: time.Unix(1, 0)}
	no := &LeagueSupport{Reason: "why", CheckedAt: time.Unix(2, 0)}
	u := &User{}
	put := func(s *LeagueSupport) *LeagueSupport {
		t.Helper()
		if err := u.UpsertFantraxMembership(Membership{Platform: PlatformFantrax, LeagueID: "L", TeamID: "T", Support: s}); err != nil {
			t.Fatal(err)
		}
		return u.Memberships[0].Support
	}
	if got := put(yes); got != yes {
		t.Errorf("first: %+v", got)
	}
	// A connect that could not read the rules keeps the last answer.
	if got := put(nil); got != yes {
		t.Errorf("no answer: %+v, want the last one", got)
	}
	if got := put(no); got != no {
		t.Errorf("new answer: %+v", got)
	}
}
