// Command persist is the Lambda function that saves clip events from Kinesis to DynamoDB.
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := awsconfig.LoadDefaultConfig(context.Background())
	if err != nil {
		log.Error("can't load AWS settings", "err", err)
		os.Exit(1)
	}
	p := &persister{
		db:     dynamodb.NewFromConfig(cfg),
		queue:  sqs.NewFromConfig(cfg),
		table:  os.Getenv("TABLE_NAME"),
		failed: os.Getenv("FAILED_QUEUE_URL"),
		log:    log,
	}
	lambda.Start(p.handle)
}
