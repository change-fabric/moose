package agentinbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// MessageTTL is how long a message lives before DynamoDB expires it.
const MessageTTL = 30 * 24 * time.Hour

// DocVersionTTL is how long a doc version lives once a newer one replaces it.
// The latest version carries no TTL, so it is always kept.
const DocVersionTTL = 90 * 24 * time.Hour

// DynamoAPI is the slice of the DynamoDB client the store uses.
type DynamoAPI interface {
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	UpdateItem(context.Context, *dynamodb.UpdateItemInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
}

func ttlAttr(t time.Time) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(t.Unix(), 10)}
}

// ClaimNonce implements Store with a conditional put on pk nonce#KEY.
func (d *Dynamo) ClaimNonce(ctx context.Context, key string, ttl time.Duration) error {
	_, err := d.Client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName:           aws.String(d.Table),
		Item:                map[string]types.AttributeValue{"pk": s("nonce#" + key), "sk": s("-"), "ttl": ttlAttr(d.now().Add(ttl))},
		ConditionExpression: aws.String("attribute_not_exists(pk)"),
	})
	var cond *types.ConditionalCheckFailedException
	if errors.As(err, &cond) {
		return ErrReplay
	}
	return err
}

// Dynamo stores items in one table keyed pk (inbox#ROLE or doc#NAME) and sk
// (a zero-padded nanosecond timestamp plus a random suffix), so sk order is
// time order and a message's sk is its poll cursor.
type Dynamo struct {
	Client DynamoAPI
	Table  string
	Now    func() time.Time
}

func (d *Dynamo) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func sortKey(t time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%020d#%s", t.UnixNano(), hex.EncodeToString(b[:]))
}

func s(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }

func str(item map[string]types.AttributeValue, k string) string {
	if v, ok := item[k].(*types.AttributeValueMemberS); ok {
		return v.Value
	}
	return ""
}

func created(item map[string]types.AttributeValue) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, str(item, "created"))
	return t
}

// PutMessage implements Store.
func (d *Dynamo) PutMessage(ctx context.Context, m Message) (Message, error) {
	now := d.now().UTC()
	m.Cursor, m.Created = sortKey(now), now
	_, err := d.Client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(d.Table),
		Item: map[string]types.AttributeValue{
			"pk": s("inbox#" + m.Role), "sk": s(m.Cursor),
			"from": s(m.From), "subject": s(m.Subject), "body": s(m.Body),
			"created": s(now.Format(time.RFC3339Nano)),
			"ttl":     ttlAttr(now.Add(MessageTTL)),
		},
	})
	return m, err
}

// Messages implements Store: items strictly after since, oldest first.
func (d *Dynamo) Messages(ctx context.Context, role, since string, limit int) ([]Message, error) {
	in := &dynamodb.QueryInput{
		TableName:              aws.String(d.Table),
		KeyConditionExpression: aws.String("pk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": s("inbox#" + role)},
		Limit:                  aws.Int32(int32(limit)),
	}
	if since != "" {
		in.KeyConditionExpression = aws.String("pk = :pk AND sk > :since")
		in.ExpressionAttributeValues[":since"] = s(since)
	}
	out, err := d.Client.Query(ctx, in)
	if err != nil {
		return nil, err
	}
	msgs := make([]Message, 0, len(out.Items))
	for _, it := range out.Items {
		msgs = append(msgs, Message{
			Role: role, Cursor: str(it, "sk"), From: str(it, "from"),
			Subject: str(it, "subject"), Body: str(it, "body"), Created: created(it),
		})
	}
	return msgs, nil
}

// PutDoc implements Store. Every put is a new version with no TTL; the
// version it replaces gets DocVersionTTL.
func (d *Dynamo) PutDoc(ctx context.Context, doc Doc) (Doc, error) {
	prev, err := d.LatestDoc(ctx, doc.Name)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Doc{}, err
	}
	now := d.now().UTC()
	doc.Version, doc.Updated = "v#"+sortKey(now), now
	_, err = d.Client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(d.Table),
		Item: map[string]types.AttributeValue{
			"pk": s("doc#" + doc.Name), "sk": s(doc.Version),
			"from": s(doc.UpdatedBy), "body": s(doc.Body),
			"created": s(now.Format(time.RFC3339Nano)),
		},
	})
	doc.Version = strings.TrimPrefix(doc.Version, "v#")
	if err != nil || prev.Version == "" {
		return doc, err
	}
	_, err = d.Client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 aws.String(d.Table),
		Key:                       map[string]types.AttributeValue{"pk": s("doc#" + doc.Name), "sk": s("v#" + prev.Version)},
		UpdateExpression:          aws.String("SET #t = :t"),
		ExpressionAttributeNames:  map[string]string{"#t": "ttl"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":t": ttlAttr(now.Add(DocVersionTTL))},
	})
	return doc, err
}

// LatestDoc implements Store.
func (d *Dynamo) LatestDoc(ctx context.Context, name string) (Doc, error) {
	out, err := d.Client.Query(ctx, &dynamodb.QueryInput{
		TableName:                 aws.String(d.Table),
		KeyConditionExpression:    aws.String("pk = :pk AND begins_with(sk, :v)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": s("doc#" + name), ":v": s("v#")},
		ScanIndexForward:          aws.Bool(false),
		Limit:                     aws.Int32(1),
	})
	if err != nil {
		return Doc{}, err
	}
	if len(out.Items) == 0 {
		return Doc{}, ErrNotFound
	}
	it := out.Items[0]
	return Doc{
		Name: name, Version: strings.TrimPrefix(str(it, "sk"), "v#"),
		UpdatedBy: str(it, "from"), Updated: created(it), Body: str(it, "body"),
	}, nil
}
