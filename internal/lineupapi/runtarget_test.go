package lineupapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	origLeague  = "lg1"
	origTeam    = "tm1"
	otherLeague = "lg2"
	otherTeam   = "tm2"
)

func fantraxIn(league, team string) Membership {
	return Membership{Platform: PlatformFantrax, LeagueID: league, TeamID: team}
}

// setConsent gives one stored league a consent that the user chose.
func setConsent(t *testing.T, u *User, league string, on bool) {
	t.Helper()
	for i := range u.Memberships {
		if u.Memberships[i].LeagueID == league {
			u.Memberships[i].AutoApply, u.Memberships[i].ConsentRecorded = on, true
			return
		}
	}
	t.Fatalf("no membership for %s", league)
}

// The original league must run exactly as it did before memberships: the
// league of the deployment, the PROVEN team, and the user's own consent. The
// answer must not depend on whether connect stored a membership for it.
func TestResolveRunTarget_OriginalLeagueIsUnchanged(t *testing.T) {
	for _, stored := range []bool{false, true} {
		for _, consent := range []bool{false, true} {
			for _, selected := range []string{"", origLeague} {
				u := &User{TeamID: origTeam, AutoApply: consent}
				if stored {
					// What connect stores: false, with no record that the
					// user decided it.
					u.Memberships = []Membership{fantraxIn(origLeague, origTeam)}
				}
				got, err := ResolveRunTarget(u, origTeam, origLeague, selected)
				if err != nil {
					t.Fatal(err)
				}
				if got.LeagueID != origLeague || got.TeamID != origTeam || got.AutoApply != consent {
					t.Errorf("stored=%v consent=%v selected=%q: got %+v", stored, consent, selected, got)
				}
			}
		}
	}
}

// A profile that names no team is an old record, not a different team. The
// user's consent decides, as before.
func TestResolveRunTarget_AProfileWithNoTeamKeepsTheUsersConsent(t *testing.T) {
	got, err := ResolveRunTarget(&User{AutoApply: true}, origTeam, origLeague, "")
	if err != nil || !got.AutoApply || got.TeamID != origTeam {
		t.Errorf("got %+v, %v; want the proven team with consent on", got, err)
	}
}

func TestResolveRunTarget_UnknownConsentIsOff(t *testing.T) {
	for name, u := range map[string]*User{
		"profile not read": nil,
		"the profile names another team than the proven one": {TeamID: "tm9", AutoApply: true},
	} {
		got, err := ResolveRunTarget(u, origTeam, origLeague, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.AutoApply {
			t.Errorf("%s: consent is on", name)
		}
		if got.Note == "" {
			t.Errorf("%s: no note; a run that proposes only must say why", name)
		}
		if got.TeamID != origTeam || got.LeagueID != origLeague {
			t.Errorf("%s: target = %+v, want the original league", name, got)
		}
	}
}

// The league and the team come from the membership, never from the original.
func TestResolveRunTarget_SecondLeagueUsesItsOwnTeam(t *testing.T) {
	u := &User{TeamID: origTeam, Memberships: []Membership{
		fantraxIn(origLeague, origTeam), fantraxIn(otherLeague, otherTeam)}}
	got, err := ResolveRunTarget(u, origTeam, origLeague, otherLeague)
	if err != nil {
		t.Fatal(err)
	}
	if got.LeagueID != otherLeague || got.TeamID != otherTeam {
		t.Errorf("got %+v, want %s/%s", got, otherLeague, otherTeam)
	}
}

// Until rosterbot-2d8z.2, a run for another league only proposes, whatever the
// stored consent of that league or of the original league is.
func TestResolveRunTarget_SecondLeagueOnlyProposes(t *testing.T) {
	for _, orig := range []bool{false, true} {
		for _, other := range []bool{false, true} {
			u := &User{TeamID: origTeam, AutoApply: orig, Memberships: []Membership{
				fantraxIn(origLeague, origTeam), fantraxIn(otherLeague, otherTeam)}}
			setConsent(t, u, otherLeague, other)
			got, err := ResolveRunTarget(u, origTeam, origLeague, otherLeague)
			if err != nil {
				t.Fatal(err)
			}
			if got.AutoApply {
				t.Errorf("original=%v other=%v: a run for another league may write", orig, other)
			}
			if got.Note == "" {
				t.Errorf("original=%v other=%v: no note says why", orig, other)
			}
		}
	}
}

// A run for a league that the user is not in must stop. The original league is
// not a fallback: the run would then set a lineup that nobody asked for.
func TestResolveRunTarget_UnknownLeagueStops(t *testing.T) {
	for name, u := range map[string]*User{
		"profile not read": nil,
		"not a member":     {TeamID: origTeam, AutoApply: true},
		"sleeper league": {TeamID: origTeam, Memberships: []Membership{
			{Platform: PlatformSleeper, LeagueID: otherLeague, TeamID: "s1"}}},
		"no team stored": {TeamID: origTeam, Memberships: []Membership{fantraxIn(otherLeague, "")}},
	} {
		got, err := ResolveRunTarget(u, origTeam, origLeague, otherLeague)
		if !errors.Is(err, ErrLeagueNotAvailable) {
			t.Errorf("%s: err = %v, want ErrLeagueNotAvailable", name, err)
		}
		if got != (RunTarget{}) {
			t.Errorf("%s: a refusal returned a usable target %+v", name, got)
		}
	}
}

// The setter writes both values, so a revert of the deploy reads the correct
// one, and it changes no other league.
func TestSetOriginalAutoApply(t *testing.T) {
	for _, on := range []bool{true, false} {
		u := &User{TeamID: origTeam, AutoApply: !on, Memberships: []Membership{
			fantraxIn(origLeague, origTeam), fantraxIn(otherLeague, otherTeam)}}
		setConsent(t, u, otherLeague, !on)
		u.SetOriginalAutoApply(on)
		if u.AutoApply != on || u.Memberships[0].AutoApply != on || !u.Memberships[0].ConsentRecorded {
			t.Errorf("on=%v: user=%v membership=%+v", on, u.AutoApply, u.Memberships[0])
		}
		if u.OriginalAutoApply() != on {
			t.Errorf("on=%v: OriginalAutoApply = %v", on, u.OriginalAutoApply())
		}
		if u.Memberships[1].AutoApply != !on {
			t.Errorf("on=%v: the second league changed", on)
		}
	}
}

// The stored value decides once it is recorded. This is the override that
// AllMemberships and the run path had, removed.
func TestRecordedConsentOfTheOriginalLeagueDecides(t *testing.T) {
	u := &User{TeamID: origTeam, AutoApply: true, Memberships: []Membership{fantraxIn(origLeague, origTeam)}}
	setConsent(t, u, origLeague, false)
	got, err := ResolveRunTarget(u, origTeam, origLeague, "")
	if err != nil || got.AutoApply {
		t.Errorf("run target = %+v, %v; want the recorded off", got, err)
	}
	if u.AllMemberships()[0].AutoApply {
		t.Error("the list shows on while the run path reads off")
	}
}

// oldWrite is a read and a write by code from before this change. It sets
// User.AutoApply only, and it loses the fields that it does not know.
func oldWrite(t *testing.T, u *User, on bool) *User {
	t.Helper()
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"consent_recorded":true`) {
		t.Fatalf("the marker is not in the stored record, so this test proves nothing: %s", b)
	}
	old := strings.ReplaceAll(string(b), `,"consent_recorded":true`, "")
	if strings.Contains(old, "consent_recorded") {
		t.Fatalf("could not remove the marker: %s", old)
	}
	var out User
	if err := json.Unmarshal([]byte(old), &out); err != nil {
		t.Fatal(err)
	}
	out.AutoApply = on
	return &out
}

// During a deploy, or after a revert, old code can write the record again. The
// latest choice of the user must win, in both directions.
func TestConsentSurvivesAWriteByOldCode(t *testing.T) {
	for _, latest := range []bool{false, true} {
		u := &User{TeamID: origTeam, Memberships: []Membership{fantraxIn(origLeague, origTeam)}}
		u.SetOriginalAutoApply(!latest)
		u = oldWrite(t, u, latest)
		if got := u.OriginalAutoApply(); got != latest {
			t.Errorf("latest choice %v, run path reads %v", latest, got)
		}
	}
}

// The next connect saves the copy. The consent of the user must be the same
// before and after it.
func TestUpsertSavesTheUsersConsentForTheOriginalTeam(t *testing.T) {
	for _, on := range []bool{false, true} {
		for _, stored := range []bool{false, true} {
			u := &User{TeamID: origTeam, AutoApply: on}
			if stored {
				u.Memberships = []Membership{fantraxIn(origLeague, origTeam)}
			}
			if err := u.UpsertFantraxMembership(fantraxIn(origLeague, origTeam)); err != nil {
				t.Fatal(err)
			}
			if err := u.UpsertFantraxMembership(fantraxIn(otherLeague, otherTeam)); err != nil {
				t.Fatal(err)
			}
			if m := u.Memberships[0]; m.AutoApply != on || !m.ConsentRecorded {
				t.Errorf("on=%v stored=%v: original = %+v", on, stored, m)
			}
			if m := u.Memberships[1]; m.AutoApply || m.ConsentRecorded {
				t.Errorf("on=%v stored=%v: second league = %+v, want off", on, stored, m)
			}
		}
	}
}

// A year rollover gives the league and the team new ids. The user's consent
// stays, as it did when User.AutoApply was the only value.
func TestRolloverKeepsTheUsersConsent(t *testing.T) {
	for _, on := range []bool{false, true} {
		u := &User{TeamID: origTeam, Memberships: []Membership{fantraxIn(origLeague, origTeam)}}
		u.SetOriginalAutoApply(on)
		u.DropFantraxTeam(origTeam)
		u.TeamID = "tm1-next"
		if err := u.UpsertFantraxMembership(fantraxIn("lg1-next", "tm1-next")); err != nil {
			t.Fatal(err)
		}
		if got := u.OriginalAutoApply(); got != on {
			t.Errorf("consent %v became %v at the rollover", on, got)
		}
	}
}

// The settings page, the admin page and the run path must show one value. The
// two stored values differ here only to show which one a route reads.
func TestRoutesShowTheConsentThatTheRunPathReads(t *testing.T) {
	users := NewFileUserStore(t.TempDir())
	if err := users.CreateUser(context.Background(), &User{ID: "op", Role: RoleAdmin, Status: UserActive,
		TeamID: origTeam, AutoApply: true, Memberships: []Membership{{Platform: PlatformFantrax,
			LeagueID: origLeague, TeamID: origTeam, ConsentRecorded: true}}}); err != nil {
		t.Fatal(err)
	}
	secret := []byte("s")
	h := Handler(Config{Users: users, Enrollments: users, SessionSecret: secret, WebAuthn: testWebAuthn(t)})
	for _, path := range []string{"/v1/me", "/v1/tenants"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, signedReq(t, secret, http.MethodGet, path, "op", 0))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"auto_apply":false`) {
			t.Errorf("%s = %d %s, want auto_apply false", path, rec.Code, rec.Body)
		}
	}
}
