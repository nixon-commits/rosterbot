package ddbuser

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
	"github.com/nixon-commits/rosterbot/internal/lineupapi/ddbuser/ddbusertest"
)

func TestConnectLaunches_RoundTripAndVersion(t *testing.T) {
	ctx := context.Background()
	st := NewWithAPI(ddbusertest.New(), "test-table")

	zero, err := st.GetConnectLaunches(ctx)
	if err != nil || zero != (lineupapi.ConnectLaunches{}) {
		t.Fatalf("empty table = %+v, %v; want the zero value", zero, err)
	}
	if err := st.PutConnectLaunches(ctx, lineupapi.ConnectLaunches{Count: 1, WindowStart: 1700000000}); err != nil {
		t.Fatalf("first Put: %v", err)
	}
	if err := st.PutConnectLaunches(ctx, lineupapi.ConnectLaunches{Count: 1}); !errors.Is(err, lineupapi.ErrConnectLaunchesConflict) {
		t.Fatalf("Put that asserts no record = %v, want a conflict", err)
	}
	got, err := st.GetConnectLaunches(ctx)
	if err != nil || got.Count != 1 || got.WindowStart != 1700000000 || got.Version == "" {
		t.Fatalf("read back = %+v, %v", got, err)
	}
	stale := got
	got.Count = 2
	if err := st.PutConnectLaunches(ctx, got); err != nil {
		t.Fatalf("Put at the version read: %v", err)
	}
	stale.Count = 2
	if err := st.PutConnectLaunches(ctx, stale); !errors.Is(err, lineupapi.ErrConnectLaunchesConflict) {
		t.Fatalf("Put at a stale version = %v, want a conflict — a lost launch is not counted", err)
	}
}

// Signup and account deletion are how a caller gets a new connect budget.
// Neither may touch the deployment's count, and the count is not a user.
func TestConnectLaunches_SurviveAccountDeletion(t *testing.T) {
	ctx := context.Background()
	st := NewWithAPI(ddbusertest.New(), "test-table")
	if err := st.CreateUser(ctx, &lineupapi.User{ID: "alice", Email: "a@example.test"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutConnectLaunches(ctx, lineupapi.ConnectLaunches{Count: 7, WindowStart: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUser(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetConnectLaunches(ctx); err != nil || got.Count != 7 {
		t.Fatalf("count after an account deletion = %+v, %v; want 7", got, err)
	}
	if users, err := st.ListUsers(ctx); err != nil || len(users) != 0 {
		t.Fatalf("ListUsers = %d users, %v; want none", len(users), err)
	}
}

// The rosterbot-6my check: `ver = :v` must bind the type that `ver` is stored
// with, or DynamoDB never finds the condition true.
func TestPutConnectLaunchesConditionValueType(t *testing.T) {
	api := &recordingAPI{}
	if err := NewWithAPI(api, "test-table").PutConnectLaunches(context.Background(),
		lineupapi.ConnectLaunches{Count: 3, Version: "3"}); err != nil {
		t.Fatal(err)
	}
	if got := *api.lastPut.ConditionExpression; got != "ver = :v" {
		t.Fatalf("condition = %q", got)
	}
	bound, stored := api.lastPut.ExpressionAttributeValues[":v"], api.lastPut.Item["ver"]
	if _, ok := bound.(*types.AttributeValueMemberN); !ok || typeName(bound) != typeName(stored) {
		t.Fatalf(":v is %s and ver is %s, want both a number", typeName(bound), typeName(stored))
	}
	if _, leaked := api.lastPut.Item[attrVersion]; leaked {
		t.Error("the item carries a copy of Version")
	}
}
