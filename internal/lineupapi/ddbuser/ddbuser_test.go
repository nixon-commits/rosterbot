package ddbuser_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/ddbuser"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/ddbuser/ddbusertest"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/enrollmenttest"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/pushdevicetest"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/usertest"
)

func cred(id string) webauthn.Credential {
	return webauthn.Credential{ID: []byte(id), PublicKey: []byte("pk-" + id)}
}

func queryWithCondition(expr string) *dynamodb.QueryInput {
	return &dynamodb.QueryInput{
		TableName:              aws.String("test-table"),
		KeyConditionExpression: aws.String(expr),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: "USER#a"},
		},
	}
}

func TestStore_Conformance(t *testing.T) {
	usertest.Run(t, func(t *testing.T) lineupapi.UserStore {
		return ddbuser.NewWithAPI(ddbusertest.New(), "test-table")
	})
}

// TestListActive_PaginatesTheScan pins the one behaviour a single-page double
// can never show. DynamoDB applies a scan's page limit BEFORE the filter, so a
// page can contain no matching profiles and still carry a continuation key. A
// reader that stops on an empty page drops every tenant past that boundary —
// and the fan-out would then simply not run their jobs, with nothing failing
// anywhere to say so.
func TestListActive_PaginatesTheScan(t *testing.T) {
	ctx := context.Background()
	api := ddbusertest.New()
	api.ScanPageSize = 2 // small enough to force several pages
	store := ddbuser.NewWithAPI(api, "test-table")

	const want = 7
	for _, name := range []lineupapi.UserID{"a", "b", "c", "d", "e", "f", "g"} {
		u := &lineupapi.User{
			ID: name, Email: string(name) + "@example.test",
			Role: lineupapi.RoleMember, Status: lineupapi.UserActive,
		}
		if err := store.CreateUser(ctx, u); err != nil {
			t.Fatalf("CreateUser(%s): %v", name, err)
		}
		// Each user also writes an EMAIL# pointer item, so the raw item count
		// is well above the profile count and pages land mid-stream.
		if err := store.PutCredential(ctx, name, cred(string(name))); err != nil {
			t.Fatalf("PutCredential(%s): %v", name, err)
		}
	}

	got, err := store.ListActive(ctx)
	if err != nil {
		t.Fatalf("ListActive: %v", err)
	}
	if len(got) != want {
		t.Fatalf("ListActive returned %d users, want %d — the scan stopped early, "+
			"so the job fan-out would silently skip the missing tenants", len(got), want)
	}
}

// TestUnknownConditionIsRejected guards the double itself. Its value depends
// entirely on refusing expressions it does not understand: the moment it starts
// waving one through, every conditional write in ddbuser is untested and the
// suite goes green regardless.
func TestUnknownConditionIsRejected(t *testing.T) {
	api := ddbusertest.New()
	// "pk = :pk" became a known form when DeleteUser's item-collection sweep
	// arrived, so the unknown example here must stay one step ahead of the
	// store's real vocabulary.
	_, err := api.Query(context.Background(), queryWithCondition("pk = :pk AND sk = :sk"))
	if err == nil {
		t.Fatal("double accepted an unrecognised key condition; it must fail loudly " +
			"so a new expression cannot pass unchecked")
	}
}

// TestScanFilterMatchesTheMarshalledAttribute pins the two facts that made
// ListActive silently return nothing on the first attempt.
//
// attributevalue keys on the Go FIELD name, honouring `dynamodbav` tags and
// ignoring `json` ones — so User.Status marshals to "Status", and a filter
// written against "status" matches no item at all. ListActive would then return
// zero users forever, the fan-out would run for nobody, and nothing anywhere
// would fail. A rename of the Go field reintroduces exactly that, so the name
// is asserted rather than trusted.
//
// The same tag blindness means User.Version — `json:"-"` — WOULD be persisted,
// leaving a stale copy of the optimistic-concurrency token inside the body it
// describes, shadowing the real `ver` attribute.
func TestScanFilterMatchesTheMarshalledAttribute(t *testing.T) {
	ctx := context.Background()
	api := ddbusertest.New()
	store := ddbuser.NewWithAPI(api, "test-table")

	u := &lineupapi.User{ID: "alice", Email: "a@example.test", Status: lineupapi.UserActive}
	if err := store.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	item, err := api.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String("test-table"),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: "USER#alice"},
			"sk": &types.AttributeValueMemberS{Value: "PROFILE"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := item.Item["Status"]; !ok {
		keys := make([]string, 0, len(item.Item))
		for k := range item.Item {
			keys = append(keys, k)
		}
		t.Fatalf("stored item has no \"Status\" attribute (has %v); ListActive's "+
			"filter names it, so a mismatch makes the scan match nothing and the "+
			"fan-out run for no one", keys)
	}
	if _, ok := item.Item["Version"]; ok {
		t.Error("stored item carries a \"Version\" attribute; the opaque " +
			"concurrency token must never be persisted into the body it describes, " +
			"where it would shadow the real `ver` attribute")
	}
	if _, ok := item.Item["ver"]; !ok {
		t.Error("stored item has no `ver` attribute; conditional writes have nothing to assert on")
	}
}

func TestStore_EnrollmentConformance(t *testing.T) {
	enrollmenttest.Run(t, func(t *testing.T) lineupapi.EnrollmentStore {
		return ddbuser.NewWithAPI(ddbusertest.New(), "test-table")
	})
}

// TestEnrollment_UnusedItemHasNoUsedAtAttribute pins the trap that made every
// redemption fail on the first attempt.
//
// RedeemEnrollment's single-use guarantee is the condition
// attribute_not_exists(UsedAt), so ABSENCE has to mean "unused". But
// attributevalue encodes a zero time.Time as the string "0001-01-01T00:00:00Z"
// rather than omitting it — `json:"omitempty"` does not apply, because
// attributevalue honours `dynamodbav` tags and ignores `json` ones. Left alone
// the attribute always exists, the condition never passes, and an enrollment
// link is unusable from the moment it is minted. For a recovery link that means
// no way back into the account at all.
//
// This is the third place the same tag blindness has bitten (see also the
// Status filter and the persisted Version), which is why it is asserted rather
// than remembered.
func TestEnrollment_UnusedItemHasNoUsedAtAttribute(t *testing.T) {
	ctx := context.Background()
	api := ddbusertest.New()
	store := ddbuser.NewWithAPI(api, "test-table")

	_, hash, err := lineupapi.MintEnrollmentToken()
	if err != nil {
		t.Fatal(err)
	}
	err = store.CreateEnrollment(ctx, hash, lineupapi.Enrollment{
		UserID: "alice", ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := api.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String("test-table"),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: "ENROLL#" + hash},
			"sk": &types.AttributeValueMemberS{Value: "TOKEN"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := out.Item["UsedAt"]; ok {
		t.Fatalf("unused enrollment carries a UsedAt attribute (%v); "+
			"attribute_not_exists(UsedAt) can then never pass and the link is "+
			"unusable from the moment it is minted", v)
	}
	if _, ok := out.Item["expires_at"]; !ok {
		t.Error("no expires_at attribute; the table's TTL has nothing to reap, so " +
			"spent links would accumulate forever")
	}
}

// TestClaimTeam_SurvivesALostVersionRace reproduces the source-2 case from
// rosterbot-spb9: a writer landing between ClaimTeam's own GetUser and PutUser
// bumps `ver`, so PutUser's condition (`ver = :v`) fails on the version
// ClaimTeam actually read — a routine lost optimistic-concurrency race, not a
// broken claim. Before the retry loop this surfaced as a PERMANENT
// ErrUserConflict indistinguishable from the genuine "no profile" case, even
// though calling ClaimTeam again with the exact same arguments would have
// succeeded.
func TestClaimTeam_SurvivesALostVersionRace(t *testing.T) {
	ctx := context.Background()
	api := ddbusertest.New()
	store := ddbuser.NewWithAPI(api, "test-table")

	u := &lineupapi.User{ID: "alice", Email: "alice@example.test", Role: lineupapi.RoleMember, Status: lineupapi.UserActive}
	if err := store.CreateUser(ctx, u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Fires exactly once, on the read ClaimTeam performs after it has already
	// won the team-pointer claim — simulating an independent writer (a passkey
	// registration, a token-version bump, another ClaimTeam) landing in the
	// same window and bumping `ver` before ClaimTeam's own PutUser lands.
	bumped := false
	api.AfterGetItem = func(pk, sk string) {
		if bumped || pk != "USER#alice" || sk != "PROFILE" {
			return
		}
		bumped = true
		api.BumpVersion(pk, sk)
	}

	if err := store.ClaimTeam(ctx, "alice", "team-7"); err != nil {
		t.Fatalf("ClaimTeam: %v — a lost version race must be retried, not reported as a "+
			"permanent conflict", err)
	}
	if !bumped {
		t.Fatal("the hook never fired; this test proves nothing without the simulated race")
	}

	got, ok, err := store.GetUser(ctx, "alice")
	if err != nil || !ok {
		t.Fatalf("GetUser after ClaimTeam: ok=%v err=%v", ok, err)
	}
	if got.TeamID != "team-7" {
		t.Fatalf("TeamID = %q, want %q — the retried claim did not land", got.TeamID, "team-7")
	}
}

// The account is deleted while connect adds a league: DeleteUser completes
// after the existence check and before the profile update. DeleteUser could not
// know the new claim, so the claim must not stay with no user to release it.
// FileUserStore holds a mutex for the full call and cannot reach this.
func TestClaimFantraxMembership_LeavesNoClaimForADeletedUser(t *testing.T) {
	ctx := context.Background()
	api := ddbusertest.New()
	store := ddbuser.NewWithAPI(api, "test-table")
	for _, id := range []lineupapi.UserID{"alice", "bob"} {
		u := &lineupapi.User{ID: id, Email: string(id) + "@example.test", Role: lineupapi.RoleMember, Status: lineupapi.UserActive}
		if err := store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	deleted := false
	api.AfterGetItem = func(pk, sk string) {
		if deleted || pk != "USER#alice" || sk != "PROFILE" {
			return
		}
		deleted = true
		if err := store.DeleteUser(ctx, "alice"); err != nil {
			t.Errorf("DeleteUser: %v", err)
		}
	}

	m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-2"}
	if err := store.ClaimFantraxMembership(ctx, "alice", m); !errors.Is(err, lineupapi.ErrUserConflict) {
		t.Fatalf("claim for a deleted user = %v, want ErrUserConflict", err)
	}
	if !deleted {
		t.Fatal("the hook never fired; this test proves nothing without the race")
	}
	if err := store.ClaimTeam(ctx, "bob", "team-2"); err != nil {
		t.Fatalf("bob's claim = %v, want nil: the claim belongs to nobody", err)
	}
}

func TestStore_PushDeviceConformance(t *testing.T) {
	pushdevicetest.Run(t, func(t *testing.T) lineupapi.PushDeviceStore {
		return ddbuser.NewWithAPI(ddbusertest.New(), "test-table")
	})
}

// TestPutPushDeviceHealsDuplicateTokenRows mirrors the file store's heal test:
// two concurrent registrations of one token can both read "no existing match"
// and both write a row (the idempotency scan is read-then-write). The seeded
// state below is that lost race; the next registration must collapse it, or
// the tenant receives every notification twice forever — a duplicate of a
// LIVE token never draws ErrDeviceGone, so nothing else ever prunes it.
func TestPutPushDeviceHealsDuplicateTokenRows(t *testing.T) {
	ctx := context.Background()
	api := ddbusertest.New()
	store := ddbuser.NewWithAPI(api, "test-table")

	if _, err := store.PutPushDevice(ctx, "u1", lineupapi.PushDevice{
		Token: "tok", Environment: "production", BundleID: "dev.rosterbot.app",
	}); err != nil {
		t.Fatalf("first put: %v", err)
	}

	if _, err := api.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String("test-table"),
		Item: map[string]types.AttributeValue{
			"pk":    &types.AttributeValueMemberS{Value: "USER#u1"},
			"sk":    &types.AttributeValueMemberS{Value: "PUSHDEVICE#dup-id"},
			"ID":    &types.AttributeValueMemberS{Value: "dup-id"},
			"Token": &types.AttributeValueMemberS{Value: "tok"},
		},
	}); err != nil {
		t.Fatalf("seed duplicate: %v", err)
	}

	healed, err := store.PutPushDevice(ctx, "u1", lineupapi.PushDevice{
		Token: "tok", Environment: "production", BundleID: "dev.rosterbot.app",
	})
	if err != nil {
		t.Fatalf("healing put: %v", err)
	}
	got, err := store.PushDevices(ctx, "u1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("re-registration must collapse duplicate token rows to one, got %d", len(got))
	}
	if got[0].ID != healed.ID {
		t.Fatalf("the surviving row (%s) must be the one the registration returned (%s)", got[0].ID, healed.ID)
	}
}
