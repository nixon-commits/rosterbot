package lineupapi

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAllMembershipsProjectsFantraxTeam(t *testing.T) {
	created := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	u := &User{TeamID: "7", CreatedAt: created}

	got := u.AllMemberships()
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].Platform != PlatformFantrax {
		t.Errorf("Platform = %q, want %q", got[0].Platform, PlatformFantrax)
	}
	if got[0].TeamID != "7" {
		t.Errorf("TeamID = %q, want 7", got[0].TeamID)
	}
	if !got[0].Writable {
		t.Error("Writable = false, want true — Fantrax is the platform we write to")
	}
	if !got[0].AddedAt.Equal(created) {
		t.Errorf("AddedAt = %v, want %v", got[0].AddedAt, created)
	}
}

// The every-existing-tenant case: no record in the store has a Memberships
// field, so it decodes to nil and must render as "Fantrax only".
func TestAllMembershipsWithNilSliceIsFantraxOnly(t *testing.T) {
	u := &User{TeamID: "7", Memberships: nil}
	if len(u.AllMemberships()) != 1 {
		t.Fatalf("len = %d, want 1", len(u.AllMemberships()))
	}
}

// A tenant invited but not yet connected has no proven team, so there is no
// Fantrax membership to project. Inventing one with an empty TeamID would
// claim a league binding that does not exist.
func TestAllMembershipsOmitsFantraxWhenNoTeamProven(t *testing.T) {
	u := &User{TeamID: ""}
	if len(u.AllMemberships()) != 0 {
		t.Fatalf("len = %d, want 0", len(u.AllMemberships()))
	}
}

func TestAllMembershipsAppendsSleeperAfterFantrax(t *testing.T) {
	u := &User{
		TeamID: "7",
		Memberships: []Membership{
			{Platform: PlatformSleeper, LeagueID: "123", DisplayName: "Dynasty"},
		},
	}
	got := u.AllMemberships()
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Platform != PlatformFantrax {
		t.Errorf("first = %q, want fantrax first", got[0].Platform)
	}
	if got[1].LeagueID != "123" {
		t.Errorf("LeagueID = %q, want 123", got[1].LeagueID)
	}
	if got[1].Writable {
		t.Error("Writable = true for a Sleeper membership; Sleeper has no write API")
	}
}

// The projection must not alias the stored slice: a caller appending to the
// result would otherwise mutate the user record it came from.
func TestAllMembershipsDoesNotAliasStoredSlice(t *testing.T) {
	u := &User{Memberships: []Membership{{Platform: PlatformSleeper, LeagueID: "1"}}}
	got := u.AllMemberships()
	got[0].LeagueID = "mutated"
	if u.Memberships[0].LeagueID != "1" {
		t.Errorf("stored LeagueID = %q, want 1 — AllMemberships aliased the slice",
			u.Memberships[0].LeagueID)
	}
}

// Writable is what a client reads to decide whether to offer a write action,
// and the spec justified denormalising it on the grounds that exactly one
// constructor sets it. That is a convention, not a guarantee: a hand-edited
// record, a restored backup, or a second constructor added later all put a
// true on disk with nothing to stop them. The projection is the one place
// every reader passes through, so enforce it there and the invariant holds
// whatever the store says.
func TestAllMembershipsForcesSleeperUnwritable(t *testing.T) {
	u := &User{
		TeamID: "7",
		Memberships: []Membership{
			{Platform: PlatformSleeper, LeagueID: "123", Writable: true},
		},
	}
	got := u.AllMemberships()
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[1].Writable {
		t.Error("a stored Writable:true Sleeper membership was projected verbatim; " +
			"Sleeper has no write API, so no route may report one as writable")
	}
	if !got[0].Writable {
		t.Error("the projected Fantrax membership lost Writable; it is the platform " +
			"this bot actually writes to")
	}
	// The stored record must not be edited on the way past — AllMemberships is
	// a read, and mutateUser writes back whatever the User holds.
	if !u.Memberships[0].Writable {
		t.Error("AllMemberships mutated the stored membership rather than its copy")
	}
}

// A stored Fantrax membership is listed with its league id, before Sleeper,
// and it is NOT writable: the run path acts on the original team only until
// rosterbot-2d8z.1.2. The store value of Writable is not trusted either way.
func TestAllMembershipsListsStoredFantraxLeagues(t *testing.T) {
	u := &User{
		TeamID: "tm1", AutoApply: true,
		Memberships: []Membership{
			{Platform: PlatformSleeper, LeagueID: "s1"},
			{Platform: PlatformFantrax, LeagueID: "lg2", TeamID: "tm2", DisplayName: "Two", AutoApply: false, Writable: true},
		},
	}
	got := u.AllMemberships()
	if len(got) != 3 {
		t.Fatalf("got %d memberships, want 3: %+v", len(got), got)
	}
	if got[0].Platform != PlatformFantrax || got[0].TeamID != "tm1" || !got[0].AutoApply || !got[0].Writable {
		t.Errorf("first = %+v, want the projected original league with the user's auto_apply", got[0])
	}
	if got[1].LeagueID != "lg2" || got[1].TeamID != "tm2" || got[1].AutoApply || got[1].Writable {
		t.Errorf("second = %+v, want stored fantrax lg2, not writable, auto_apply off", got[1])
	}
	if got[2].Platform != PlatformSleeper || got[2].Writable {
		t.Errorf("third = %+v, want sleeper, not writable", got[2])
	}
}

// When the original team is also a stored membership, it is listed one time.
// Two rows for one team would make a client show the league twice.
func TestAllMembershipsDoesNotListTheOriginalTeamTwice(t *testing.T) {
	u := &User{
		TeamID: "tm1", AutoApply: true,
		Memberships: []Membership{{Platform: PlatformFantrax, LeagueID: "lg1", TeamID: "tm1", AutoApply: false}},
	}
	got := u.AllMemberships()
	if len(got) != 1 || got[0].LeagueID != "lg1" || !got[0].Writable {
		t.Fatalf("got %+v, want only the stored lg1 membership, writable", got)
	}
}

// The run path authorizes a write to the original team from User.AutoApply
// (cmd/tenantcreds.go). The list must show THAT value. A stored "false" beside
// a user value of true would tell the user that the bot does not write, while
// it does. Other leagues show their own value.
func TestAllMembershipsShowsTheConsentTheRunPathReadsForTheOriginalTeam(t *testing.T) {
	for _, userConsent := range []bool{true, false} {
		u := &User{
			TeamID: "tm1", AutoApply: userConsent,
			Memberships: []Membership{
				{Platform: PlatformFantrax, LeagueID: "lg1", TeamID: "tm1", AutoApply: !userConsent},
				{Platform: PlatformFantrax, LeagueID: "lg2", TeamID: "tm2", AutoApply: !userConsent},
			},
		}
		got := u.AllMemberships()
		if len(got) != 2 {
			t.Fatalf("got %+v, want 2 memberships", got)
		}
		if got[0].AutoApply != userConsent {
			t.Errorf("original league auto_apply = %v, want the user's %v", got[0].AutoApply, userConsent)
		}
		if got[1].AutoApply != !userConsent {
			t.Errorf("second league auto_apply = %v, want its own %v", got[1].AutoApply, !userConsent)
		}
		if u.Memberships[0].AutoApply == userConsent {
			t.Error("AllMemberships changed the stored membership")
		}
	}
}

func TestUpsertFantraxMembershipKeepsConsentAndAddedAt(t *testing.T) {
	u := &User{}
	first := Membership{Platform: PlatformFantrax, LeagueID: "lg1", TeamID: "tm1", DisplayName: "Old"}
	if err := u.UpsertFantraxMembership(first); err != nil {
		t.Fatal(err)
	}
	u.Memberships[0].AutoApply = true
	added := u.Memberships[0].AddedAt
	if added.IsZero() {
		t.Fatal("AddedAt must be set on the first write")
	}
	again := Membership{Platform: PlatformFantrax, LeagueID: "lg1", TeamID: "tm1", DisplayName: "New", AutoApply: false}
	if err := u.UpsertFantraxMembership(again); err != nil {
		t.Fatal(err)
	}
	if len(u.Memberships) != 1 {
		t.Fatalf("got %d memberships, want 1", len(u.Memberships))
	}
	m := u.Memberships[0]
	if !m.AutoApply || !m.AddedAt.Equal(added) || m.DisplayName != "New" {
		t.Errorf("after reconnect = %+v; want auto_apply kept, AddedAt kept, name updated", m)
	}
}

// A new team in the same league is a different roster. Consent to write to
// the old one is not consent to write to the new one.
func TestUpsertFantraxMembershipDropsConsentWhenTheTeamChanges(t *testing.T) {
	u := &User{Memberships: []Membership{{Platform: PlatformFantrax, LeagueID: "lg1", TeamID: "tm1", AutoApply: true}}}
	if err := u.UpsertFantraxMembership(Membership{Platform: PlatformFantrax, LeagueID: "lg1", TeamID: "tm9"}); err != nil {
		t.Fatal(err)
	}
	if m := u.Memberships[0]; m.TeamID != "tm9" || m.AutoApply {
		t.Errorf("got %+v, want team tm9 with auto_apply off", m)
	}
}

func TestUpsertFantraxMembershipRefusesBadInput(t *testing.T) {
	for name, m := range map[string]Membership{
		"sleeper":   {Platform: PlatformSleeper, LeagueID: "l", TeamID: "t"},
		"no league": {Platform: PlatformFantrax, TeamID: "t"},
		"no team":   {Platform: PlatformFantrax, LeagueID: "l"},
	} {
		if err := (&User{}).UpsertFantraxMembership(m); !errors.Is(err, ErrInvalidMembership) {
			t.Errorf("%s: err = %v, want ErrInvalidMembership", name, err)
		}
	}
}

func TestFantraxTeamIDsCoversTheOriginalAndEveryMembership(t *testing.T) {
	u := &User{TeamID: "tm1", Memberships: []Membership{
		{Platform: PlatformFantrax, LeagueID: "lg1", TeamID: "tm1"},
		{Platform: PlatformFantrax, LeagueID: "lg2", TeamID: "tm2"},
		{Platform: PlatformSleeper, LeagueID: "s1", TeamID: "sleeper-user"},
	}}
	got := u.FantraxTeamIDs()
	if len(got) != 2 || got[0] != "tm1" || got[1] != "tm2" {
		t.Fatalf("FantraxTeamIDs = %v, want [tm1 tm2]", got)
	}
}

// "off" must be on the wire, as in /v1/me and /v1/tenants. An absent field
// reads as "this server does not know", not as "the bot does not write".
func TestMembershipsOutAlwaysSendsAutoApply(t *testing.T) {
	b, err := json.Marshal(MembershipsOut([]Membership{{Platform: PlatformFantrax, LeagueID: "lg2", TeamID: "tm2"}}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"auto_apply":false`) {
		t.Errorf("wire = %s, want auto_apply:false", b)
	}
}
