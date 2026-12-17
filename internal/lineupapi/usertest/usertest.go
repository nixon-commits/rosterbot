// Package usertest is the shared conformance suite for lineupapi.UserStore
// implementations, on the same reasoning as identitytest and s3blobtest: the
// contract is not expressible in the method signatures, so a store that ignores
// it still compiles and still satisfies the interface.
//
// Three properties in particular are invisible to the type system and each has
// a concrete failure behind it:
//
//   - Optimistic concurrency on the profile. Ignore User.Version and you are
//     back to blind last-writer-wins, the bug rosterbot-crq.2 closed.
//   - One claimant per team. Let two users hold one Fantrax team and both
//     tenants' hourly jobs optimize and apply to the same roster, each reading
//     the other's changes as drift, fighting every hour, invisibly.
//   - Credentials as independent keys. Fold them back into the profile and a
//     concurrent registration and login contend again.
package usertest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
)

func cred(id, pk string) webauthn.Credential {
	return webauthn.Credential{ID: []byte(id), PublicKey: []byte(pk)}
}

// Run exercises the whole UserStore contract. newStore must return a
// freshly-empty store on every call; subtests do not share state.
func Run(t *testing.T, newStore func(t *testing.T) lineupapi.UserStore) {
	t.Helper()
	ctx := context.Background()

	newUser := func(id lineupapi.UserID) *lineupapi.User {
		return &lineupapi.User{
			ID: id, DisplayName: string(id), Email: string(id) + "@example.test",
			Role: lineupapi.RoleMember, Status: lineupapi.UserActive,
		}
	}
	seed := func(t *testing.T) (lineupapi.UserStore, *lineupapi.User) {
		t.Helper()
		s := newStore(t)
		u := newUser("alice")
		if err := s.CreateUser(ctx, u); err != nil {
			t.Fatalf("seeding CreateUser: %v", err)
		}
		return s, u
	}

	t.Run("UnknownUserIsNotAnError", func(t *testing.T) {
		s := newStore(t)
		u, ok, err := s.GetUser(ctx, "nobody")
		if err != nil || ok || u != nil {
			t.Fatalf("GetUser(unknown) = (%v, %v, %v), want (nil, false, nil)", u, ok, err)
		}
	})

	t.Run("RoundTrip", func(t *testing.T) {
		s, want := seed(t)
		got, ok, err := s.GetUser(ctx, want.ID)
		if err != nil || !ok {
			t.Fatalf("GetUser: ok=%v err=%v", ok, err)
		}
		if got.DisplayName != want.DisplayName || got.Email != want.Email ||
			got.Role != want.Role || got.Status != want.Status {
			t.Fatalf("round trip lost fields: got %+v want %+v", got, want)
		}
		if got.AutoApply {
			t.Error("AutoApply must default false — a new tenant must not have the " +
				"bot writing to their roster until they opt in")
		}
	})

	// POST /v1/signup's cap and cleanup key on Origin, and they read it back
	// through ListUsers — so a store that dropped it on either path would
	// silently stop bounding the one unauthenticated route.
	t.Run("OriginRoundTripsThroughGetAndList", func(t *testing.T) {
		s := newStore(t)
		u := newUser("signed-up")
		u.Origin = lineupapi.UserOriginSignup
		if err := s.CreateUser(ctx, u); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		if err := s.CreateUser(ctx, newUser("invited")); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		got, ok, err := s.GetUser(ctx, "signed-up")
		if err != nil || !ok || got.Origin != lineupapi.UserOriginSignup {
			t.Fatalf("GetUser origin = %q (ok=%v err=%v), want %q", got.Origin, ok, err, lineupapi.UserOriginSignup)
		}
		all, err := s.ListUsers(ctx)
		if err != nil {
			t.Fatalf("ListUsers: %v", err)
		}
		origins := map[lineupapi.UserID]string{}
		for _, lu := range all {
			origins[lu.ID] = lu.Origin
		}
		if origins["signed-up"] != lineupapi.UserOriginSignup || origins["invited"] != "" {
			t.Fatalf("ListUsers origins = %v, want only the signed-up user marked", origins)
		}
	})

	t.Run("MembershipsRoundTrip", func(t *testing.T) {
		// Memberships is a slice of structs containing a time.Time, and it
		// crosses two entirely different codecs: JSON by field tag in
		// FileUserStore, DynamoDB by Go field NAME in ddbuser's whole-struct
		// MarshalMap. Nothing in the interface makes either carry it. If
		// ddbuser ever moves to explicit attributes — it already hand-builds
		// pk/sk/ver — this field disappears in production while every
		// handler-level test in lineupapi keeps passing, because those tests
		// use the file store.
		s := newStore(t)

		// A tenant created before this field existed has none, which decodes
		// to nil. That is every record in production today, so it must read
		// back as an empty list rather than as a decode failure.
		bare := newUser("bare")
		if err := s.CreateUser(ctx, bare); err != nil {
			t.Fatalf("CreateUser(bare): %v", err)
		}
		got, ok, err := s.GetUser(ctx, bare.ID)
		if err != nil || !ok {
			t.Fatalf("GetUser(bare): ok=%v err=%v", ok, err)
		}
		if len(got.Memberships) != 0 {
			t.Errorf("Memberships = %+v, want none for a record that never had any",
				got.Memberships)
		}

		addedAt := time.Date(2026, 8, 21, 9, 30, 15, 0, time.UTC)
		joined := newUser("joined")
		joined.Memberships = []lineupapi.Membership{{
			Platform:    lineupapi.PlatformSleeper,
			LeagueID:    "1312135439800356864",
			TeamID:      "456",
			DisplayName: "Palm Trees & Promethazine",
			// True here even though the API refuses to write a writable
			// Sleeper membership, and deliberately so: a false bool cannot
			// tell "persisted" from "dropped by the codec", which is the
			// failure this subtest exists to catch. It is safe to store
			// because AllMemberships forces the invariant at projection time
			// rather than trusting what is on disk.
			Writable: true,
			AddedAt:  addedAt,
		}}
		if err := s.CreateUser(ctx, joined); err != nil {
			t.Fatalf("CreateUser(joined): %v", err)
		}
		got, ok, err = s.GetUser(ctx, joined.ID)
		if err != nil || !ok {
			t.Fatalf("GetUser(joined): ok=%v err=%v", ok, err)
		}
		if len(got.Memberships) != 1 {
			t.Fatalf("Memberships = %+v, want the one that was stored", got.Memberships)
		}
		m, want := got.Memberships[0], joined.Memberships[0]
		if m.Platform != want.Platform || m.LeagueID != want.LeagueID ||
			m.TeamID != want.TeamID || m.DisplayName != want.DisplayName ||
			m.Writable != want.Writable {
			t.Errorf("membership = %+v, want %+v", m, want)
		}
		// Equal, not ==: a codec is free to round-trip an instant in a
		// different location, and == compares the wall clock and the location.
		if !m.AddedAt.Equal(want.AddedAt) {
			t.Errorf("AddedAt = %v, want %v", m.AddedAt, want.AddedAt)
		}
	})

	t.Run("CreateIsConditionalOnAbsence", func(t *testing.T) {
		s, u := seed(t)
		again := newUser(u.ID)
		again.Email = "different@example.test"
		if err := s.CreateUser(ctx, again); !errors.Is(err, lineupapi.ErrUserConflict) {
			t.Fatalf("re-creating an existing user = %v, want ErrUserConflict", err)
		}
	})

	t.Run("EmailIsUnique", func(t *testing.T) {
		s, u := seed(t)
		other := newUser("bob")
		other.Email = u.Email
		if err := s.CreateUser(ctx, other); !errors.Is(err, lineupapi.ErrEmailTaken) {
			t.Fatalf("second user with same email = %v, want ErrEmailTaken", err)
		}
	})

	t.Run("GetReportsAVersion", func(t *testing.T) {
		s, u := seed(t)
		got, _, err := s.GetUser(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Version == "" {
			t.Fatal("GetUser returned an empty Version; the empty version means " +
				"'no record exists' and a write carrying it is a create, so an " +
				"existing record reporting it would turn every update into a " +
				"failed create")
		}
	})

	t.Run("StaleVersionIsRejected", func(t *testing.T) {
		s, u := seed(t)
		first, _, _ := s.GetUser(ctx, u.ID)
		second, _, _ := s.GetUser(ctx, u.ID)

		first.DisplayName = "winner"
		if err := s.PutUser(ctx, first); err != nil {
			t.Fatalf("first write: %v", err)
		}
		second.DisplayName = "loser"
		if err := s.PutUser(ctx, second); !errors.Is(err, lineupapi.ErrUserConflict) {
			t.Fatalf("stale write = %v, want ErrUserConflict", err)
		}
		got, _, _ := s.GetUser(ctx, u.ID)
		if got.DisplayName != "winner" {
			t.Fatalf("DisplayName = %q, want %q — the losing write overwrote the "+
				"winner, which is the blind last-writer-wins bug this version exists "+
				"to prevent", got.DisplayName, "winner")
		}
	})

	t.Run("PutAdvancesTheVersionInPlace", func(t *testing.T) {
		s, u := seed(t)
		got, _, _ := s.GetUser(ctx, u.ID)
		before := got.Version
		got.DisplayName = "one"
		if err := s.PutUser(ctx, got); err != nil {
			t.Fatal(err)
		}
		if got.Version == before {
			t.Fatal("PutUser did not advance Version in place; the same value must be " +
				"writable again without a re-read")
		}
		got.DisplayName = "two"
		if err := s.PutUser(ctx, got); err != nil {
			t.Fatalf("second write with the advanced version: %v", err)
		}
	})

	t.Run("TeamHasExactlyOneClaimant", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, alice.ID, "team-7"); err != nil {
			t.Fatalf("first claim: %v", err)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-7"); !errors.Is(err, lineupapi.ErrTeamTaken) {
			t.Fatalf("second claim on the same team = %v, want ErrTeamTaken — two "+
				"tenants on one roster means both hourly jobs apply to it and fight", err)
		}
		got, _, _ := s.GetUser(ctx, alice.ID)
		if got.TeamID != "team-7" {
			t.Fatalf("TeamID = %q, want team-7", got.TeamID)
		}
	})

	t.Run("ReclaimingYourOwnTeamIsFine", func(t *testing.T) {
		s, alice := seed(t)
		if err := s.ClaimTeam(ctx, alice.ID, "team-7"); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, alice.ID, "team-7"); err != nil {
			t.Fatalf("re-claiming own team = %v, want nil — a reconnect must not "+
				"lock the user out of the team they already hold", err)
		}
	})

	// A second Fantrax league is a second team. It must hold its own claim,
	// and it must not move the original team.
	t.Run("ClaimFantraxMembershipStoresTheLeagueAndLeavesTeamID", func(t *testing.T) {
		s, alice := seed(t)
		if err := s.ClaimTeam(ctx, alice.ID, "team-1"); err != nil {
			t.Fatal(err)
		}
		m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-2", DisplayName: "Two"}
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatalf("ClaimFantraxMembership: %v", err)
		}
		got, _, _ := s.GetUser(ctx, alice.ID)
		if got.TeamID != "team-1" {
			t.Fatalf("TeamID = %q, want team-1 — a second league must not move the original team", got.TeamID)
		}
		if len(got.Memberships) != 1 {
			t.Fatalf("Memberships = %+v, want one", got.Memberships)
		}
		gm := got.Memberships[0]
		if gm.Platform != lineupapi.PlatformFantrax || gm.LeagueID != "lg-2" || gm.TeamID != "team-2" || gm.DisplayName != "Two" {
			t.Fatalf("stored membership = %+v", gm)
		}
		if gm.AutoApply {
			t.Error("AutoApply must default false for a new league — the bot must not write to it until the user opts in")
		}
	})

	// A store that loses this shows the league as "not checked" after each
	// connect, and nothing else fails.
	t.Run("ClaimFantraxMembershipStoresTheLeagueSupport", func(t *testing.T) {
		s, alice := seed(t)
		at := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
		m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-2",
			Support: &lineupapi.LeagueSupport{Reason: "why", CheckedAt: at}}
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatal(err)
		}
		got, _, _ := s.GetUser(ctx, alice.ID)
		sup := got.Memberships[0].Support
		if sup == nil || sup.Supported || sup.Reason != "why" || !sup.CheckedAt.Equal(at) {
			t.Fatalf("support = %+v, want the stored one", sup)
		}
	})

	t.Run("ClaimFantraxMembershipSharesTheTeamClaimWithClaimTeam", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-7"); err != nil {
			t.Fatal(err)
		}
		m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-7"}
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); !errors.Is(err, lineupapi.ErrTeamTaken) {
			t.Fatalf("membership on a team bob holds = %v, want ErrTeamTaken", err)
		}
		got, _, _ := s.GetUser(ctx, alice.ID)
		if len(got.Memberships) != 0 {
			t.Fatalf("a refused claim stored a membership: %+v", got.Memberships)
		}
		m.TeamID = "team-9"
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-9"); !errors.Is(err, lineupapi.ErrTeamTaken) {
			t.Fatalf("ClaimTeam on a team alice holds through a membership = %v, want ErrTeamTaken", err)
		}
	})

	t.Run("ClaimFantraxMembershipAgainKeepsTheUsersConsent", func(t *testing.T) {
		s, alice := seed(t)
		m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-2", DisplayName: "Old"}
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatal(err)
		}
		got, _, _ := s.GetUser(ctx, alice.ID)
		got.Memberships[0].AutoApply = true
		if err := s.PutUser(ctx, got); err != nil {
			t.Fatal(err)
		}
		m.DisplayName = "New"
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatalf("second claim of own league: %v", err)
		}
		got, _, _ = s.GetUser(ctx, alice.ID)
		if len(got.Memberships) != 1 || !got.Memberships[0].AutoApply || got.Memberships[0].DisplayName != "New" {
			t.Fatalf("after reconnect = %+v, want one membership, auto_apply kept, name New", got.Memberships)
		}
	})

	t.Run("ClaimFantraxMembershipRefusesBadInputAndUnknownUser", func(t *testing.T) {
		s, alice := seed(t)
		bad := lineupapi.Membership{Platform: lineupapi.PlatformSleeper, LeagueID: "l", TeamID: "t"}
		if err := s.ClaimFantraxMembership(ctx, alice.ID, bad); !errors.Is(err, lineupapi.ErrInvalidMembership) {
			t.Fatalf("sleeper membership = %v, want ErrInvalidMembership", err)
		}
		ok := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "l", TeamID: "t"}
		if err := s.ClaimFantraxMembership(ctx, "nobody", ok); !errors.Is(err, lineupapi.ErrUserConflict) {
			t.Fatalf("unknown user = %v, want ErrUserConflict", err)
		}
	})

	// A different team in the same league replaces the old one on the profile.
	// After that write nothing names the old team, so DeleteUser cannot
	// release it. The claim must come off here, or the team stays poisoned.
	t.Run("ClaimFantraxMembershipReleasesTheTeamItReplaces", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-old"}
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatal(err)
		}
		m.TeamID = "team-new"
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-new"); !errors.Is(err, lineupapi.ErrTeamTaken) {
			t.Fatalf("bob on alice's new team = %v, want ErrTeamTaken", err)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-old"); err != nil {
			t.Fatalf("bob on the team alice no longer has = %v, want nil", err)
		}
	})

	// The replaced team can still be on the profile in another place. Its
	// claim must then stay, or a second user could take a team that is held.
	t.Run("ClaimFantraxMembershipKeepsAReplacedTeamThatIsStillUsed", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, alice.ID, "team-1"); err != nil {
			t.Fatal(err)
		}
		for _, team := range []string{"team-1", "team-2"} {
			m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: team}
			if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-1"); !errors.Is(err, lineupapi.ErrTeamTaken) {
			t.Fatalf("bob on alice's original team = %v, want ErrTeamTaken", err)
		}
	})

	t.Run("DeleteUserReleasesEveryMembershipTeamClaim", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-2"}
		if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(ctx, alice.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-2"); err != nil {
			t.Fatalf("claim after the holder was deleted = %v, want nil — a delete that keeps the claim poisons the team", err)
		}
	})

	// The year rollover: a renewed Fantrax league gives every team a new id,
	// so last season's claim must come off before connect can claim this
	// season's — and must REALLY come off, or the team stays poisoned.
	t.Run("ReleaseTeamClearsTheProfileAndFreesTheClaim", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, alice.ID, "team-2026"); err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseTeam(ctx, alice.ID, "team-2026"); err != nil {
			t.Fatalf("ReleaseTeam: %v", err)
		}
		got, _, _ := s.GetUser(ctx, alice.ID)
		if got.TeamID != "" {
			t.Fatalf("TeamID = %q after release, want empty", got.TeamID)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-2026"); err != nil {
			t.Fatalf("claiming a released team = %v, want nil — the claim was orphaned", err)
		}
		if err := s.ClaimTeam(ctx, alice.ID, "team-2027"); err != nil {
			t.Fatalf("claiming the new season's team after release: %v", err)
		}
	})

	// Connect stores the original league as a membership too. After a year
	// rollover that entry names last season's team, and the claim for it is
	// gone. An entry that stays would list a league the user does not hold.
	t.Run("ReleaseTeamRemovesTheMembershipOfThatTeam", func(t *testing.T) {
		s, alice := seed(t)
		if err := s.ClaimTeam(ctx, alice.ID, "team-2026"); err != nil {
			t.Fatal(err)
		}
		for league, team := range map[string]string{"lg-2026": "team-2026", "lg-other": "team-other"} {
			m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: league, TeamID: team}
			if err := s.ClaimFantraxMembership(ctx, alice.ID, m); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.ReleaseTeam(ctx, alice.ID, "team-2026"); err != nil {
			t.Fatalf("ReleaseTeam: %v", err)
		}
		got, _, _ := s.GetUser(ctx, alice.ID)
		if got.TeamID != "" {
			t.Errorf("TeamID = %q after release, want empty", got.TeamID)
		}
		if len(got.Memberships) != 1 || got.Memberships[0].LeagueID != "lg-other" {
			t.Errorf("memberships after release = %+v, want only lg-other", got.Memberships)
		}
	})

	t.Run("ReleaseTeamLeavesAnotherHoldersClaim", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimTeam(ctx, bob.ID, "team-7"); err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseTeam(ctx, alice.ID, "team-7"); err != nil {
			t.Fatalf("releasing a team alice never held = %v, want nil", err)
		}
		if err := s.ClaimTeam(ctx, alice.ID, "team-7"); !errors.Is(err, lineupapi.ErrTeamTaken) {
			t.Fatalf("bob's claim after alice's release = %v, want ErrTeamTaken — "+
				"one user's release must never free another user's team", err)
		}
		got, _, _ := s.GetUser(ctx, bob.ID)
		if got.TeamID != "team-7" {
			t.Fatalf("bob TeamID = %q, want team-7", got.TeamID)
		}
	})

	t.Run("ReleaseTeamIsIdempotent", func(t *testing.T) {
		s, alice := seed(t)
		if err := s.ClaimTeam(ctx, alice.ID, "team-7"); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := s.ReleaseTeam(ctx, alice.ID, "team-7"); err != nil {
				t.Fatalf("release #%d = %v, want nil", i+1, err)
			}
		}
		if err := s.ReleaseTeam(ctx, "nobody", "team-7"); err != nil {
			t.Fatalf("release for an absent user = %v, want nil", err)
		}
	})

	t.Run("CredentialsRoundTrip", func(t *testing.T) {
		s, u := seed(t)
		if got, err := s.Credentials(ctx, u.ID); err != nil || len(got) != 0 {
			t.Fatalf("new user credentials = (%v, %v), want empty", got, err)
		}
		if err := s.PutCredential(ctx, u.ID, cred("c1", "pk1")); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCredential(ctx, u.ID, cred("c2", "pk2")); err != nil {
			t.Fatal(err)
		}
		got, err := s.Credentials(ctx, u.ID)
		if err != nil || len(got) != 2 {
			t.Fatalf("Credentials = (%d, %v), want 2", len(got), err)
		}
	})

	t.Run("CredentialWritesDoNotContend", func(t *testing.T) {
		// The point of per-key credentials. Registering a new passkey while
		// another passkey's sign counter is being updated must not lose either
		// change — and must not require a retry, because the writes touch
		// different keys.
		s, u := seed(t)
		if err := s.PutCredential(ctx, u.ID, cred("c1", "pk1")); err != nil {
			t.Fatal(err)
		}
		updated := cred("c1", "pk1")
		updated.Authenticator.SignCount = 42

		if err := s.PutCredential(ctx, u.ID, updated); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCredential(ctx, u.ID, cred("c2", "pk2")); err != nil {
			t.Fatal(err)
		}
		got, err := s.Credentials(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("got %d credentials, want 2 — a registration and a sign-counter "+
				"update lost one another", len(got))
		}
		for _, c := range got {
			if string(c.ID) == "c1" && c.Authenticator.SignCount != 42 {
				t.Errorf("c1 SignCount = %d, want 42", c.Authenticator.SignCount)
			}
		}
	})

	t.Run("DeleteCredentialIsIdempotent", func(t *testing.T) {
		s, u := seed(t)
		if err := s.PutCredential(ctx, u.ID, cred("c1", "pk1")); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteCredential(ctx, u.ID, []byte("c1")); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteCredential(ctx, u.ID, []byte("c1")); err != nil {
			t.Fatalf("deleting an absent credential = %v, want nil", err)
		}
		if got, _ := s.Credentials(ctx, u.ID); len(got) != 0 {
			t.Fatalf("got %d credentials after delete, want 0", len(got))
		}
	})

	t.Run("UserByCredential", func(t *testing.T) {
		s, u := seed(t)
		if err := s.PutCredential(ctx, u.ID, cred("c1", "pk1")); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.UserByCredential(ctx, []byte("c1"))
		if err != nil || !ok || got != u.ID {
			t.Fatalf("UserByCredential = (%q, %v, %v), want (%q, true, nil)", got, ok, err, u.ID)
		}
		if _, ok, err := s.UserByCredential(ctx, []byte("nope")); err != nil || ok {
			t.Fatalf("unknown credential = (%v, %v), want (false, nil)", ok, err)
		}
	})

	t.Run("DeletedCredentialIsUnresolvable", func(t *testing.T) {
		s, u := seed(t)
		if err := s.PutCredential(ctx, u.ID, cred("c1", "pk1")); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteCredential(ctx, u.ID, []byte("c1")); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := s.UserByCredential(ctx, []byte("c1")); ok {
			t.Fatal("a revoked credential still resolves to its user; revocation " +
				"must drop the lookup index too or the credential stays usable")
		}
	})

	t.Run("ListActiveExcludesParked", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		bob.Status = lineupapi.UserParked
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		got, err := s.ListActive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != alice.ID {
			ids := make([]lineupapi.UserID, len(got))
			for i, u := range got {
				ids[i] = u.ID
			}
			t.Fatalf("ListActive = %v, want [%s] — a parked tenant must cost nothing "+
				"in the fan-out", ids, alice.ID)
		}
	})

	t.Run("CredentialMetaRoundTripsSeparatelyFromTheCredential", func(t *testing.T) {
		s, alice := seed(t)
		cred := webauthn.Credential{ID: []byte("cred-meta")}
		if err := s.PutCredential(ctx, alice.ID, cred); err != nil {
			t.Fatal(err)
		}
		t0 := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
		meta := lineupapi.CredentialMeta{Name: "Jon's phone", CreatedAt: t0}
		if err := s.PutCredentialMeta(ctx, alice.ID, cred.ID, meta); err != nil {
			t.Fatalf("PutCredentialMeta: %v", err)
		}

		metas, err := s.CredentialMetas(ctx, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := metas[lineupapi.CredentialKey(cred.ID)]
		if !ok {
			t.Fatalf("meta missing from CredentialMetas: %v", metas)
		}
		if got.Name != "Jon's phone" || !got.CreatedAt.Equal(t0) {
			t.Errorf("meta = %+v, want name + created_at round-tripped", got)
		}

		// The credential record itself must be untouched — metadata rides its
		// own key precisely so the login ceremony's sign-counter overwrite and
		// a rename can never clobber each other.
		creds, err := s.Credentials(ctx, alice.ID)
		if err != nil || len(creds) != 1 || string(creds[0].ID) != "cred-meta" {
			t.Fatalf("credential listing disturbed by meta write: %v (%v)", creds, err)
		}
	})

	t.Run("CredentialMetaAbsentForAnUnannotatedCredential", func(t *testing.T) {
		s, alice := seed(t)
		if err := s.PutCredential(ctx, alice.ID, webauthn.Credential{ID: []byte("bare")}); err != nil {
			t.Fatal(err)
		}
		metas, err := s.CredentialMetas(ctx, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(metas) != 0 {
			t.Errorf("metas = %v, want none — a pre-metadata passkey must read as "+
				"unannotated, not error and not invent a date", metas)
		}
	})

	t.Run("DeleteCredentialRemovesItsMeta", func(t *testing.T) {
		s, alice := seed(t)
		cred := webauthn.Credential{ID: []byte("cred-gone")}
		if err := s.PutCredential(ctx, alice.ID, cred); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCredentialMeta(ctx, alice.ID, cred.ID,
			lineupapi.CredentialMeta{Name: "old phone"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteCredential(ctx, alice.ID, cred.ID); err != nil {
			t.Fatal(err)
		}
		metas, err := s.CredentialMetas(ctx, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(metas) != 0 {
			t.Errorf("meta survives its credential's revocation: %v", metas)
		}
	})

	t.Run("DeleteUserRemovesCredentialMetas", func(t *testing.T) {
		s, alice := seed(t)
		cred := webauthn.Credential{ID: []byte("cred-user-gone")}
		if err := s.PutCredential(ctx, alice.ID, cred); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCredentialMeta(ctx, alice.ID, cred.ID,
			lineupapi.CredentialMeta{Name: "x"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(ctx, alice.ID); err != nil {
			t.Fatal(err)
		}
		metas, err := s.CredentialMetas(ctx, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(metas) != 0 {
			t.Errorf("metas survive user deletion: %v", metas)
		}
	})

	t.Run("DeleteUserRemovesProfileCredentialsAndIndex", func(t *testing.T) {
		s, alice := seed(t)
		cred := webauthn.Credential{ID: []byte("cred-del")}
		if err := s.PutCredential(ctx, alice.ID, cred); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(ctx, alice.ID); err != nil {
			t.Fatalf("DeleteUser: %v", err)
		}
		if _, ok, _ := s.GetUser(ctx, alice.ID); ok {
			t.Error("profile still readable after delete")
		}
		if creds, _ := s.Credentials(ctx, alice.ID); len(creds) != 0 {
			t.Errorf("credentials survive delete: %d", len(creds))
		}
		if _, ok, _ := s.UserByCredential(ctx, cred.ID); ok {
			t.Error("credential index still resolves after delete — a deleted " +
				"tenant's passkey must stop working, not merely lose its profile")
		}
		users, err := s.ListUsers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range users {
			if u.ID == alice.ID {
				t.Error("deleted user still listed")
			}
		}
	})

	t.Run("DeleteUserReleasesTheEmailAndTeamClaims", func(t *testing.T) {
		s := newStore(t)
		gone := newUser("gone")
		gone.TeamID = "team-9"
		if err := s.CreateUser(ctx, gone); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(ctx, gone.ID); err != nil {
			t.Fatalf("DeleteUser: %v", err)
		}
		// The claims must be RELEASED, not orphaned: a delete that leaves them
		// behind permanently poisons the email and the team — the same person
		// could never be re-invited and their team never reassigned.
		successor := newUser("successor")
		successor.Email = gone.Email
		successor.TeamID = gone.TeamID
		if err := s.CreateUser(ctx, successor); err != nil {
			t.Fatalf("re-creating with the deleted user's email+team: %v", err)
		}
	})

	// A claim belongs to the user it names, not to a profile that mentions the
	// same value. PutUser does not check claims, so it can build that state.
	t.Run("DeleteUserLeavesClaimsThatNameAnotherUser", func(t *testing.T) {
		s, alice := seed(t)
		bob := newUser("bob")
		bob.TeamID = "team-7"
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		alice.Email, alice.TeamID = bob.Email, bob.TeamID
		if err := s.PutUser(ctx, alice); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(ctx, alice.ID); err != nil {
			t.Fatalf("DeleteUser: %v", err)
		}
		carol := newUser("carol")
		carol.Email = bob.Email
		if err := s.CreateUser(ctx, carol); !errors.Is(err, lineupapi.ErrEmailTaken) {
			t.Errorf("carol with bob's email = %v, want ErrEmailTaken — the delete took bob's claim", err)
		}
		dave := newUser("dave")
		dave.TeamID = "team-7"
		if err := s.CreateUser(ctx, dave); !errors.Is(err, lineupapi.ErrTeamTaken) {
			t.Errorf("dave on bob's team = %v, want ErrTeamTaken — the delete took bob's claim", err)
		}
	})

	// A claim that names a user who does not exist has nobody to release it.
	t.Run("ClaimTeamForAnAbsentUserLeavesNoClaim", func(t *testing.T) {
		s, alice := seed(t)
		if err := s.ClaimTeam(ctx, "nobody", "team-7"); !errors.Is(err, lineupapi.ErrUserConflict) {
			t.Fatalf("ClaimTeam(absent user) = %v, want ErrUserConflict", err)
		}
		if err := s.ClaimTeam(ctx, alice.ID, "team-7"); err != nil {
			t.Fatalf("alice's claim = %v, want nil: the refused claim stayed behind", err)
		}
	})

	t.Run("DeleteUserOnAnAbsentUserIsNotAnError", func(t *testing.T) {
		s := newStore(t)
		if err := s.DeleteUser(ctx, "nobody"); err != nil {
			t.Fatalf("DeleteUser(absent) = %v — the caller's intent is satisfied "+
				"either way, and erroring invites a check-then-act race", err)
		}
	})

	t.Run("ListUsersIncludesParked", func(t *testing.T) {
		s, _ := seed(t)
		bob := newUser("bob")
		bob.Status = lineupapi.UserParked
		if err := s.CreateUser(ctx, bob); err != nil {
			t.Fatal(err)
		}
		got, err := s.ListUsers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var sawParked bool
		for _, u := range got {
			if u.ID == bob.ID && u.Status == lineupapi.UserParked {
				sawParked = true
			}
		}
		if len(got) != 2 || !sawParked {
			ids := make([]lineupapi.UserID, len(got))
			for i, u := range got {
				ids[i] = u.ID
			}
			t.Fatalf("ListUsers = %v, want both users with bob parked — the admin "+
				"directory is the only reactivate control, so a parked tenant must "+
				"stay on it", ids)
		}
	})
}
