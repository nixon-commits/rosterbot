package ddbuser

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
)

// The connect launch count is one item for the whole deployment. It is outside
// every USER# item collection on purpose: DeleteUser must not reset it.
const (
	connectLaunchesPK = "CONNECTLAUNCHES"
	connectLaunchesSK = "WINDOW"
)

var _ lineupapi.ConnectLaunchStore = (*Store)(nil)

func (st *Store) GetConnectLaunches(ctx context.Context) (lineupapi.ConnectLaunches, error) {
	out, err := st.api.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(st.table), Key: st.key(connectLaunchesPK, connectLaunchesSK),
		// A stale count would only cost a lost write and a second read.
		// Consistent makes the second read useful.
		ConsistentRead: aws.Bool(true),
	})
	if err != nil || len(out.Item) == 0 {
		return lineupapi.ConnectLaunches{}, err
	}
	var l lineupapi.ConnectLaunches
	if err := attributevalue.UnmarshalMap(out.Item, &l); err != nil {
		return lineupapi.ConnectLaunches{}, err
	}
	l.Version = versionOf(out.Item)
	return l, nil
}

func (st *Store) PutConnectLaunches(ctx context.Context, l lineupapi.ConnectLaunches) error {
	in := &dynamodb.PutItemInput{
		TableName:           aws.String(st.table),
		ConditionExpression: aws.String("attribute_not_exists(pk)"),
	}
	next := int64(1)
	if l.Version != "" {
		cur, err := strconv.ParseInt(string(l.Version), 10, 64)
		if err != nil {
			return fmt.Errorf("ddbuser: unparseable connect launch version %q: %w", l.Version, err)
		}
		in.ConditionExpression = aws.String("ver = :v")
		in.ExpressionAttributeValues = map[string]types.AttributeValue{":v": n(cur)}
		next = cur + 1
	}
	item, err := attributevalue.MarshalMap(l)
	if err != nil {
		return err
	}
	// attributevalue ignores json:"-"; see userItem.
	delete(item, attrVersion)
	item["pk"], item["sk"], item["ver"] = s(connectLaunchesPK), s(connectLaunchesSK), n(next)
	in.Item = item

	_, err = st.api.PutItem(ctx, in)
	var failed *types.ConditionalCheckFailedException
	if errors.As(err, &failed) {
		return lineupapi.ErrConnectLaunchesConflict
	}
	return err
}
