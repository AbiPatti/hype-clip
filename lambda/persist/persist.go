package main

import (
	"context"
	"errors"
	"log/slog"
	"unicode/utf8"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/aws/smithy-go"

	"github.com/AbiPatti/hype-clip/internal/history"
)

type table interface {
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
}

type queue interface {
	SendMessage(context.Context, *sqs.SendMessageInput, ...func(*sqs.Options)) (*sqs.SendMessageOutput, error)
}

type persister struct {
	db     table
	queue  queue
	table  string
	failed string // URL of the queue for records that can never be saved
	log    *slog.Logger
}

// handle tries every record, even after a failure, so one problem doesn't hold back the others.
// Kinesis then sends again everything from the first reported failure on. Records saved twice
// overwrite themselves.
func (p *persister) handle(ctx context.Context, batch events.KinesisEvent) (events.KinesisEventResponse, error) {
	var resp events.KinesisEventResponse
	saved, setAside := 0, 0
	for _, r := range batch.Records {
		seq := r.Kinesis.SequenceNumber
		err := p.save(ctx, r.Kinesis.Data)
		if err == nil {
			saved++
			continue
		}
		// After a failure this record comes back anyway. Setting it aside now would leave a copy in the
		// queue for every retry.
		if permanent(err) && len(resp.BatchItemFailures) == 0 {
			if qerr := p.setAside(ctx, seq, r.Kinesis.Data, err); qerr == nil {
				p.log.Warn("record set aside", "sequence", seq, "err", err)
				setAside++
				continue
			} else {
				err = errors.Join(err, qerr)
			}
		}
		p.log.Error("record will be retried", "sequence", seq, "err", err)
		resp.BatchItemFailures = append(resp.BatchItemFailures, events.KinesisBatchItemFailure{ItemIdentifier: seq})
	}
	p.log.Info("batch done", "saved", saved, "set_aside", setAside, "to_retry", len(resp.BatchItemFailures))
	return resp, nil
}

// badRecord marks an event that can't be read, however often it is tried.
type badRecord struct{ error }

func (p *persister) save(ctx context.Context, data []byte) error {
	e, err := history.Parse(data)
	if err != nil {
		return badRecord{err}
	}
	item, err := attributevalue.MarshalMapWithOptions(e, func(o *attributevalue.EncoderOptions) { o.TagKey = "json" })
	if err != nil {
		return badRecord{err}
	}
	item["moment"] = &types.AttributeValueMemberS{Value: e.Moment()}
	_, err = p.db.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(p.table), Item: item})
	return err
}

func permanent(err error) bool {
	if _, ok := errors.AsType[badRecord](err); ok {
		return true
	}
	apiErr, ok := errors.AsType[smithy.APIError](err)
	return ok && apiErr.ErrorCode() == "ValidationException"
}

// setAside keeps the record itself, because Kinesis forgets it after a day.
func (p *persister) setAside(ctx context.Context, seq string, data []byte, reason error) error {
	body := string(data)
	if body == "" || !utf8.ValidString(body) {
		body = "(empty or not text)"
	}
	text := func(s string) sqstypes.MessageAttributeValue {
		return sqstypes.MessageAttributeValue{DataType: aws.String("String"), StringValue: aws.String(s)}
	}
	_, err := p.queue.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl:    aws.String(p.failed),
		MessageBody: aws.String(body),
		MessageAttributes: map[string]sqstypes.MessageAttributeValue{
			"sequence": text(seq),
			"reason":   text(reason.Error()),
		},
	})
	return err
}
