package ddbuser_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/ddbuser"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/ddbuser/ddbusertest"
)

// These tests cover the interleavings and the partial failures of account
// deletion (rosterbot-8yov). They are DynamoDB-only: FileUserStore holds a
// mutex for the full call. Its partial failure is in fileuser_delete_test.go.

var errThrottled = errors.New("simulated DynamoDB failure")

func deleteFixture(t *testing.T, users ...*lineupapi.User) (*ddbusertest.API, *ddbuser.Store) {
	t.Helper()
	api := ddbusertest.New()
	store := ddbuser.NewWithAPI(api, "test-table")
	for _, u := range users {
		if err := store.CreateUser(context.Background(), u); err != nil {
			t.Fatalf("CreateUser(%s): %v", u.ID, err)
		}
	}
	return api, store
}

func member(id lineupapi.UserID, email string) *lineupapi.User {
	return &lineupapi.User{ID: id, Email: email, Role: lineupapi.RoleMember, Status: lineupapi.UserActive}
}

// failOnce makes the first delete of pk fail, and reports whether it did.
func failOnce(api *ddbusertest.API, pk string) *bool {
	fired := new(bool)
	api.BeforeDeleteItem = func(gotPK, _ string) error {
		if *fired || gotPK != pk {
			return nil
		}
		*fired = true
		return errThrottled
	}
	return fired
}

// Defect (a): two signups with one address both replace the abandoned account.
// The first deletes it and creates its own account. The second is still in its
// delete, and its claim release must not remove the first one's new claim.
func TestDeleteUser_DoesNotReleaseAClaimRetakenDuringTheDelete(t *testing.T) {
	ctx := context.Background()
	const email = "same@example.test"
	api, store := deleteFixture(t, member("abandoned", email))

	fired := false
	api.BeforeDeleteItem = func(pk, _ string) error {
		if fired || pk != "EMAIL#"+email {
			return nil
		}
		fired = true
		// The first request read the profile before this one removed it, and
		// is one step ahead: its release of the old claim lands now.
		if _, err := api.DeleteItem(ctx, &dynamodb.DeleteItemInput{
			TableName: aws.String("test-table"),
			Key: map[string]types.AttributeValue{
				"pk": &types.AttributeValueMemberS{Value: "EMAIL#" + email},
				"sk": &types.AttributeValueMemberS{Value: "USER"},
			},
		}); err != nil {
			t.Errorf("first request's claim release: %v", err)
		}
		if err := store.CreateUser(ctx, member("first", email)); err != nil {
			t.Errorf("first request's CreateUser: %v", err)
		}
		return nil
	}
	if err := store.DeleteUser(ctx, "abandoned"); err != nil {
		t.Fatalf("second request's DeleteUser: %v", err)
	}
	if !fired {
		t.Fatal("the hook never fired; this test proves nothing without the race")
	}
	if err := store.CreateUser(ctx, member("second", email)); !errors.Is(err, lineupapi.ErrEmailTaken) {
		t.Fatalf("second request's CreateUser = %v, want ErrEmailTaken — two accounts now hold one address", err)
	}
}

// Defect (b): a failure part-way must leave a state that a second DeleteUser
// can finish. The profile is the only record that names the claims, so it must
// still be there for as long as a claim is.
func TestDeleteUser_RetryAfterAFailureFreesEveryClaim(t *testing.T) {
	for _, pk := range []string{"EMAIL#gone@example.test", "TEAM#team-1", "TEAM#team-2", "USER#gone"} {
		t.Run(pk, func(t *testing.T) {
			ctx := context.Background()
			gone := member("gone", "gone@example.test")
			gone.TeamID = "team-1"
			api, store := deleteFixture(t, gone)
			m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-2"}
			if err := store.ClaimFantraxMembership(ctx, "gone", m); err != nil {
				t.Fatal(err)
			}

			fired := failOnce(api, pk)
			if err := store.DeleteUser(ctx, "gone"); !errors.Is(err, errThrottled) {
				t.Fatalf("DeleteUser = %v, want the simulated failure", err)
			}
			if !*fired {
				t.Fatal("the failure never fired")
			}
			// Every route reads the profile before it calls DeleteUser, and the
			// signup cleanup finds accounts by listing profiles. With no
			// profile, nothing would ever call DeleteUser again.
			if _, ok, err := store.GetUser(ctx, "gone"); err != nil || !ok {
				t.Errorf("profile after a failed delete: ok=%v err=%v, want it still there", ok, err)
			}
			if err := store.DeleteUser(ctx, "gone"); err != nil {
				t.Fatalf("second DeleteUser: %v", err)
			}
			if _, ok, _ := store.GetUser(ctx, "gone"); ok {
				t.Error("the profile survived the second DeleteUser")
			}
			next := member("next", "gone@example.test")
			next.TeamID = "team-1"
			if err := store.CreateUser(ctx, next); err != nil {
				t.Errorf("a new user with the deleted user's email and team = %v, want nil", err)
			}
			if err := store.ClaimTeam(ctx, "next", "team-2"); err != nil {
				t.Errorf("the deleted user's second team = %v, want nil", err)
			}
		})
	}
}

// Connect proves a team while the account is being deleted. The delete read
// the profile before the team was on it.
func TestDeleteUser_ReleasesATeamClaimedDuringTheDelete(t *testing.T) {
	ctx := context.Background()
	api, store := deleteFixture(t, member("alice", "a@example.test"), member("bob", "b@example.test"))

	fired := false
	api.BeforeDeleteItem = func(pk, sk string) error {
		if fired || pk != "USER#alice" || sk != "PROFILE" {
			return nil
		}
		fired = true
		if err := store.ClaimTeam(ctx, "alice", "team-7"); err != nil {
			t.Errorf("ClaimTeam: %v", err)
		}
		return nil
	}
	if err := store.DeleteUser(ctx, "alice"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if !fired {
		t.Fatal("the hook never fired; this test proves nothing without the race")
	}
	if _, ok, _ := store.GetUser(ctx, "alice"); ok {
		t.Error("alice's profile survived the delete")
	}
	if err := store.ClaimTeam(ctx, "bob", "team-7"); err != nil {
		t.Fatalf("bob's claim = %v, want nil: the claim belongs to nobody", err)
	}
}

// The other order: the account is deleted while ClaimTeam runs. PR 266 closed
// this for ClaimFantraxMembership only.
func TestClaimTeam_LeavesNoClaimForADeletedUser(t *testing.T) {
	ctx := context.Background()
	api, store := deleteFixture(t, member("alice", "a@example.test"), member("bob", "b@example.test"))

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
	if err := store.ClaimTeam(ctx, "alice", "team-7"); !errors.Is(err, lineupapi.ErrUserConflict) {
		t.Fatalf("claim for a deleted user = %v, want ErrUserConflict", err)
	}
	if !deleted {
		t.Fatal("the hook never fired; this test proves nothing without the race")
	}
	if err := store.ClaimTeam(ctx, "bob", "team-7"); err != nil {
		t.Fatalf("bob's claim = %v, want nil: the claim belongs to nobody", err)
	}
}

// A league gets a different team and the release of the old claim fails. The
// same call again must still free the old team: after the profile names the new
// team, nothing else knows about the old one.
func TestClaimFantraxMembership_RetryAfterAFailedReleaseFreesTheReplacedTeam(t *testing.T) {
	ctx := context.Background()
	api, store := deleteFixture(t, member("alice", "a@example.test"), member("bob", "b@example.test"))
	m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-old"}
	if err := store.ClaimFantraxMembership(ctx, "alice", m); err != nil {
		t.Fatal(err)
	}

	m.TeamID = "team-new"
	fired := failOnce(api, "TEAM#team-old")
	if err := store.ClaimFantraxMembership(ctx, "alice", m); !errors.Is(err, errThrottled) {
		t.Fatalf("ClaimFantraxMembership = %v, want the simulated failure", err)
	}
	if !*fired {
		t.Fatal("the failure never fired")
	}
	if err := store.ClaimFantraxMembership(ctx, "alice", m); err != nil {
		t.Fatalf("the same call again: %v", err)
	}
	if err := store.ClaimTeam(ctx, "bob", "team-old"); err != nil {
		t.Fatalf("bob on the replaced team = %v, want nil", err)
	}
	if err := store.ClaimTeam(ctx, "bob", "team-new"); !errors.Is(err, lineupapi.ErrTeamTaken) {
		t.Fatalf("bob on alice's new team = %v, want ErrTeamTaken", err)
	}
}

// The replaced team can already belong to another user: an interrupted
// DeleteUser releases claims before it removes the profile. The league must
// still move, and the other user's claim must stay.
func TestClaimFantraxMembership_LeavesAReplacedClaimThatNamesAnotherUser(t *testing.T) {
	ctx := context.Background()
	_, store := deleteFixture(t, member("alice", "a@example.test"), member("bob", "b@example.test"), member("carol", "c@example.test"))
	if err := store.ClaimTeam(ctx, "bob", "team-old"); err != nil {
		t.Fatal(err)
	}
	alice, _, _ := store.GetUser(ctx, "alice")
	alice.Memberships = []lineupapi.Membership{{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-old"}}
	if err := store.PutUser(ctx, alice); err != nil {
		t.Fatal(err)
	}
	m := lineupapi.Membership{Platform: lineupapi.PlatformFantrax, LeagueID: "lg-2", TeamID: "team-new"}
	if err := store.ClaimFantraxMembership(ctx, "alice", m); err != nil {
		t.Fatalf("ClaimFantraxMembership = %v, want nil", err)
	}
	if err := store.ClaimTeam(ctx, "carol", "team-old"); !errors.Is(err, lineupapi.ErrTeamTaken) {
		t.Fatalf("carol on bob's team = %v, want ErrTeamTaken", err)
	}
	if got, _, _ := store.GetUser(ctx, "alice"); got.FantraxTeamIn("lg-2") != "team-new" {
		t.Fatalf("alice's team in lg-2 = %q, want team-new", got.FantraxTeamIn("lg-2"))
	}
}

// A push token that moved to another user during the delete keeps its pointer.
func TestDeleteUser_DoesNotReleaseAPushTokenTakenDuringTheDelete(t *testing.T) {
	ctx := context.Background()
	api, store := deleteFixture(t, member("alice", "a@example.test"), member("bob", "b@example.test"), member("carol", "c@example.test"))
	device := lineupapi.PushDevice{Token: "tok", Environment: "production", BundleID: "dev.rosterbot.app"}
	if _, err := store.PutPushDevice(ctx, "alice", device); err != nil {
		t.Fatal(err)
	}
	fired := false
	api.BeforeDeleteItem = func(pk, _ string) error {
		if fired || pk != "PUSHTOKEN#tok" {
			return nil
		}
		fired = true
		if _, err := store.PutPushDevice(ctx, "bob", device); err != nil {
			t.Errorf("bob's registration: %v", err)
		}
		return nil
	}
	if err := store.DeleteUser(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if !fired {
		t.Fatal("the hook never fired; this test proves nothing without the race")
	}
	// Only the pointer lets carol's registration find and remove bob's row.
	if _, err := store.PutPushDevice(ctx, "carol", device); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.PushDevices(ctx, "bob"); len(got) != 0 {
		t.Fatalf("bob still has %d device(s) for a token carol holds: the delete removed bob's pointer", len(got))
	}
}

// conflictOnceAPI cancels the first transaction the way DynamoDB does when
// another write on the same item is in progress.
type conflictOnceAPI struct {
	*ddbusertest.API
	fired bool
}

func (a *conflictOnceAPI) TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	if !a.fired {
		a.fired = true
		return nil, &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{
			{Code: aws.String("None")}, {Code: aws.String("TransactionConflict")},
		}}
	}
	return a.API.TransactWriteItems(ctx, in, o...)
}

// Reported to connect, this cancellation would look like a fault. It is the
// same routine race as a moved version (rosterbot-spb9).
func TestClaimTeam_SurvivesATransactionConflict(t *testing.T) {
	ctx := context.Background()
	mem, setup := deleteFixture(t, member("alice", "a@example.test"))
	api := &conflictOnceAPI{API: mem}
	if err := ddbuser.NewWithAPI(api, "test-table").ClaimTeam(ctx, "alice", "team-7"); err != nil {
		t.Fatalf("ClaimTeam = %v, want the conflict absorbed", err)
	}
	if !api.fired {
		t.Fatal("the conflict never fired")
	}
	if got, _, _ := setup.GetUser(ctx, "alice"); got.TeamID != "team-7" {
		t.Fatalf("TeamID = %q, want team-7", got.TeamID)
	}
}
