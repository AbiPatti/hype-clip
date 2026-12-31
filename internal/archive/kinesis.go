package archive

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kinesis"

	"github.com/AbiPatti/hype-clip/internal/history"
)

// Kinesis returns a send function for a stream. The region and login come from the usual AWS settings.
func Kinesis(ctx context.Context, stream string) (func(context.Context, history.Event) error, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	if cfg.Region == "" {
		return nil, errors.New("KINESIS_STREAM is set but AWS_REGION isn't")
	}
	client := kinesis.NewFromConfig(cfg)
	return func(ctx context.Context, e history.Event) error {
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		// Events with the same partition key share a shard, which keeps a channel's clips in order.
		_, err = client.PutRecord(ctx, &kinesis.PutRecordInput{
			StreamName:   aws.String(stream),
			PartitionKey: aws.String(e.Channel),
			Data:         data,
		})
		return err
	}, nil
}
