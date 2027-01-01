# Clip history on AWS

Every finished clip is saved permanently, with the reason it was made: the score, how many people reacted and the word they used most.
Twitch keeps the video but knows none of that.

**Result:** the first 15 clips were stored, 7 of them made from live chat. Live clips were in the
database within about 3 seconds of Twitch having them ready.

![DynamoDB table with one row per clip: channel, time, chatters, score, top word](images/aws/dynamodb.png)

```
clipper --> Kinesis --> Lambda --> DynamoDB
                          |
                          +--> SQS (records that can't be saved)
```

| Part | What it is | Its job here |
|---|---|---|
| Kinesis | A stream that keeps events in order for 24 hours | Holds clips while the next step is slow or down |
| Lambda | Code that AWS runs when events arrive | Saves each clip. Written in Go, in [`lambda/persist`](../lambda/persist) |
| DynamoDB | A NoSQL database that finds items by key | The permanent history |
| SQS | A message queue | Keeps broken records for a person to look at |
| IAM role | A set of permissions | Lets the function touch only these parts |

All of it is described in one file, [`deploy/aws/template.yaml`](../deploy/aws/template.yaml), so one command creates it and one deletes it.

## Step by step

### 1. Preview
`sam deploy` compares the template with what exists and lists the changes before making any.

![Seven resources to add: stream, table, queue, function, its trigger, logs and role](images/aws/changeset.png)

### 2. Create
CloudFormation creates the parts in the right order and keeps them together as one stack. If a step fails, it undoes the others.

![All seven resources in the stack, each marked CREATE_COMPLETE](images/aws/stack.png)

### 3. A clip arrives
The clipper sends each finished clip to Kinesis in the background. The first peak is 8 clips from earlier days, sent when the stream was first connected.
The small ones after it are a deliberately broken record and the first live clips.

![Records read from the stream over time: a peak of 8, then single records](images/aws/kinesis.png)

### 4. The function runs
Kinesis starts the function, and records it can't save go to SQS.

![The function with Kinesis as its trigger and SQS as its destination](images/aws/lambda.png)

Its log shows one live clip being saved. The function used 37 MB of its 128 MB and took under a second, including its first connection to DynamoDB.

![Function log: batch done, saved 1, set aside 0, to retry 0](images/aws/lambda-log.png)

## When something goes wrong

| What fails | What happens |
|---|---|
| AWS can't be reached | Clips are still made. They wait on the PC and are sent later, even after a restart |
| The same clip is sent twice | The key is the channel, the time and the clip ID, so it overwrites itself |
| DynamoDB is down | The function reports which records failed, and Kinesis delivers them again for up to 23 hours |
| A record is broken | It moves to SQS at once, so it can't block the ones behind it |

The last one was tried on AWS by putting the text `not json` into the stream. The table didn't change, the queue received one message, and the function logged:

```
"msg":"record set aside" ... "err":"not a clip event: invalid character 'o' in literal null (expecting 'u')"
"msg":"batch done","saved":0,"set_aside":1,"to_retry":0
```

The other three are covered by tests, and by running the real programs against a local stand-in for AWS. They were not provoked on AWS itself.

## Why these parts

- **Kinesis is more than this needs.** At a few clips an hour, a queue or a direct write to DynamoDB would do. It was chosen to work with a real event stream, and it
  lets other readers use the same clips later without touching the clipper.
- **DynamoDB, not a relational database.** There is one question to answer, the clips of a channel in order of time, and there is no database server to run.
- **No fixed number of retries.** That would treat a database outage like a broken record and throw away good clips.
- **The role is written by hand.** The one SAM generates can read every stream in the account.

## Cost
One Kinesis shard costs about $0.015 an hour in `us-east-1`, or $0.36 a day, even when idle. The rest is billed by use and is close to nothing at this volume.
The stack is only meant to run while it is being used.

## Deploy it yourself
You need an AWS account, the [AWS CLI](https://aws.amazon.com/cli/) and the
[SAM CLI](https://docs.aws.amazon.com/serverless-application-model/latest/developerguide/install-sam-cli.html). Use an IAM user instead of the root user.

```
aws login
cd deploy/aws
sam build
sam deploy
```

Put the `StreamName` it prints in `.env` as `KINESIS_STREAM`, set `AWS_REGION=us-east-1`, and start HypeClip with `-clips`. Practice mode sends nothing.

GitHub Actions can deploy the same stack, without a stored key: see [ci.md](ci.md).

To delete everything, including the saved clips:

```
sam delete
```

SAM also keeps an S3 bucket for uploads, in a second stack called `aws-sam-cli-managed-default`. Empty the bucket and delete that stack in the AWS console.

## Known gaps
- The dashboard reads clips from the clipper, not from DynamoDB.
- Nothing raises an alarm when a record lands in the SQS queue.
- No test runs against the stack after a deploy.
