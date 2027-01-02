# Automated checks and deployment

Every change is built and tested on a clean Linux machine by GitHub Actions. Deploying to AWS uses the same checks, and is started by hand.

```
push to main or pull request --> CI:  Go tests | Go lint | Dashboard | Secret scan

Run workflow, by hand ---------> the same CI --> log in to AWS --> sam deploy
                                  any failure stops here
```

## The checks
[`ci.yml`](../.github/workflows/ci.yml) runs four jobs at the same time.

![A finished run: Go tests, Go lint, Dashboard and Secret scan all passed in 2 minutes 29 seconds](images/ci/checks.png)

| Job | What it does | What it catches |
|---|---|---|
| Go tests | Builds every program and the Lambda function, then runs all tests with the race detector, in random order, against a real Redis | Broken behavior, and two goroutines using the same data at once |
| Go lint | Reads the code without running it, with [golangci-lint](https://golangci-lint.run/) | Ignored errors, unused results, outdated calls, formatting |
| Dashboard | Installs the exact locked packages, tests the page logic, checks types and builds | A page that no longer works or compiles |
| Secret scan | Searches every commit ever made with [gitleaks](https://github.com/gitleaks/gitleaks) | A key that was committed, even if it was deleted later |

These checks have already found problems that every test run on the development PC had passed:

- **Chat could be lost when stopping.** If `hype` came back just as `ingest` was being stopped, `ingest` still believed it was down and skipped its last delivery.
  It now always tries once more, and logs what it couldn't deliver.
- **The dashboard could go silent after Redis restarted.** If Redis refused the new subscription, the connection stayed open but nothing ever arrived.
  The listener now starts over after any error.
- **The load tester could lose its own first message**, by sending it a moment before the test began.
- **Two tests shared data between goroutines without a lock.**

## Deploying
[`deploy.yml`](../.github/workflows/deploy.yml) runs when someone selects **Run workflow** on the Actions page. It does not run on every push, because the
[AWS stack](aws.md) costs money for as long as it exists, and an unrelated change would recreate a stack that had been deleted on purpose.

Here the four checks pass first, and only then does the deploy start. It updated the running Lambda function in 1 minute 15 seconds.

![A deploy run: four checks connected to a deploy job, all passed in 3 minutes 16 seconds](images/ci/deploy.png)

### No stored AWS key
A key saved in GitHub would work for anyone who got hold of it, until someone noticed. Instead, each deploy gets its own short login, using OpenID Connect (OIDC):

1. GitHub gives the job a signed note saying which repository and branch it runs for.
2. The job shows the note to AWS and asks for the deploy role.
3. AWS checks the signature, and that the note names the `main` branch of this repository.
4. AWS returns a login that expires after 15 minutes.

[`github-role.yaml`](../deploy/aws/github-role.yaml) defines that role. The role can only change the parts of the `hypeclip` stack.

### Pull requests from strangers
Their code is tested, but it can't reach AWS. Pull requests never start the deploy workflow, GitHub gives forks no secrets, and AWS refuses a note that doesn't name the `main` branch.

### Set it up once
Log in with the [AWS CLI](https://aws.amazon.com/cli/), then create the role from the project folder. These commands are for PowerShell. A fork also needs its own `Owner`, `OwnerId` and `Repository` values.

```
aws login
$id = (Invoke-RestMethod https://api.github.com/repos/AbiPatti/hype-clip).id
aws cloudformation deploy --region us-east-1 --stack-name hypeclip-github --template-file deploy/aws/github-role.yaml --capabilities CAPABILITY_IAM --parameter-overrides "RepositoryId=$id"
aws cloudformation describe-stacks --region us-east-1 --stack-name hypeclip-github --query "Stacks[0].Outputs[0].OutputValue" --output text
```

Save the last line it prints as a repository secret called `AWS_ROLE_ARN`, under **Settings > Secrets and variables > Actions**. The role costs nothing. To remove it:

```
aws cloudformation delete-stack --region us-east-1 --stack-name hypeclip-github
```

## Choices
- **Actions are pinned to a commit.** A tag like `v7` can be moved to different code. A commit can't.
- **The function is built before the AWS login**, so build tools never run with access to the account.
- **The account number is hidden** in the logs, which are public.
- **The role is limited by name.** Everything it can change starts with `hypeclip-`, apart from event source mappings and function tags, which it can change across the account.

## Known gaps
- The role can edit the permissions of the function's own role, because that is part of the stack. Someone able to push to `main` could use this to gain more access.
- Nothing tests the live system after a deploy.
- The checks cover each part with fakes. None of them connects to Twitch.
