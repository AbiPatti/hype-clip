package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/smithy-go"

	"github.com/AbiPatti/hype-clip/internal/history"
)

// fakeTable keeps one item per key, like DynamoDB. fail gives errors by clip ID.
type fakeTable struct {
	items map[string]map[string]types.AttributeValue
	fail  map[string]error
}

func text(v types.AttributeValue) string {
	s, _ := v.(*types.AttributeValueMemberS)
	if s == nil {
		return ""
	}
	return s.Value
}

func (f *fakeTable) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	if err := f.fail[text(in.Item["id"])]; err != nil {
		return nil, err
	}
	f.items[text(in.Item["channel"])+"/"+text(in.Item["moment"])] = in.Item
	return &dynamodb.PutItemOutput{}, nil
}

type fakeQueue struct {
	bodies []string
	err    error
}

func (f *fakeQueue) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.bodies = append(f.bodies, *in.MessageBody)
	return &sqs.SendMessageOutput{}, nil
}

func setup() (*persister, *fakeTable, *fakeQueue) {
	db := &fakeTable{items: map[string]map[string]types.AttributeValue{}, fail: map[string]error{}}
	q := &fakeQueue{}
	return &persister{db: db, queue: q, table: "clips", failed: "url", log: slog.New(slog.DiscardHandler)}, db, q
}

func clip(id string) string {
	data, _ := json.Marshal(history.Event{Version: history.Version, ID: id, Channel: "xqc", Score: 6.5, URL: "https://clips/" + id, SpikeAt: time.Unix(1, 0)})
	return string(data)
}

// run delivers records numbered from 1 and returns the numbers reported as failed.
func run(t *testing.T, p *persister, records ...string) []string {
	t.Helper()
	var batch events.KinesisEvent
	for i, data := range records {
		batch.Records = append(batch.Records, events.KinesisEventRecord{
			Kinesis: events.KinesisRecord{SequenceNumber: string(rune('1' + i)), Data: []byte(data)},
		})
	}
	resp, err := p.handle(t.Context(), batch)
	if err != nil {
		t.Fatal(err)
	}
	var failed []string
	for _, f := range resp.BatchItemFailures {
		failed = append(failed, f.ItemIdentifier)
	}
	return failed
}

func TestRepeatedClipIsStoredOnce(t *testing.T) {
	p, db, _ := setup()
	if failed := run(t, p, clip("a"), clip("b"), clip("a")); failed != nil {
		t.Errorf("failed: %v", failed)
	}
	run(t, p, clip("a"))
	if len(db.items) != 2 {
		t.Errorf("%d items, want 2", len(db.items))
	}
	item := db.items["xqc/1970-01-01T00:00:01Z#a"]
	if score, ok := item["score"].(*types.AttributeValueMemberN); !ok || score.Value != "6.5" || text(item["url"]) != "https://clips/a" {
		t.Errorf("stored %v", item)
	}
}

func TestOutageRetriesFromFirstFailure(t *testing.T) {
	p, db, q := setup()
	db.fail["b"] = errors.New("connection refused")
	if failed := run(t, p, clip("a"), clip("b"), clip("c")); !slices.Equal(failed, []string{"2"}) {
		t.Errorf("failed %v, want 2", failed)
	}
	if len(db.items) != 2 || len(q.bodies) != 0 {
		t.Errorf("%d saved, %d set aside; the clip after the failure should be saved too", len(db.items), len(q.bodies))
	}
	delete(db.fail, "b")
	if failed := run(t, p, clip("b"), clip("c")); failed != nil || len(db.items) != 3 {
		t.Errorf("after recovery: failed %v, %d items", failed, len(db.items))
	}
}

func TestBadRecordIsSetAsideOnceDuringOutage(t *testing.T) {
	p, db, q := setup()
	db.fail["a"] = errors.New("connection refused")
	for range 5 {
		if failed := run(t, p, clip("a"), "not json"); !slices.Equal(failed, []string{"1", "2"}) {
			t.Fatalf("failed %v", failed)
		}
	}
	delete(db.fail, "a")
	if failed := run(t, p, clip("a"), "not json"); failed != nil || len(q.bodies) != 1 {
		t.Errorf("failed %v, set aside %d times", failed, len(q.bodies))
	}
}

func TestBadRecordsAreSetAside(t *testing.T) {
	p, db, q := setup()
	db.fail["big"] = &smithy.GenericAPIError{Code: "ValidationException"}
	records := []string{"not json", "", "\xff\xfe", clip("big"), clip("a")}
	if failed := run(t, p, records...); failed != nil {
		t.Errorf("failed: %v", failed)
	}
	if len(db.items) != 1 || len(q.bodies) != 4 || q.bodies[0] != "not json" {
		t.Errorf("%d saved, set aside %q", len(db.items), q.bodies)
	}
	q.err = errors.New("queue down")
	if failed := run(t, p, "not json", clip("b")); !slices.Equal(failed, []string{"1"}) {
		t.Errorf("a record that can't be set aside must be retried, got %v", failed)
	}
}
