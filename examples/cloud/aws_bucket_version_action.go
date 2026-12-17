package main

import (
	"fmt"
	"regexp"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/shell"
)

// zoidberg:action aws bucket version

// How long to wait before a check that says "not yet" is read again. A test
// sets it small.
var awsWait = 2 * time.Second

// awsBucketVersion turns on versioning of an S3 bucket.
func awsBucketVersion() cli.Action {
	return cli.Action{
		Name:  "version",
		Short: "Turn on versioning of an S3 bucket that exists (a bucket that is not there fails the run: it is not created)",
		Params: []cli.Param{
			{Name: "profile", Usage: "the aws profile, from ~/.aws/config: a name, never a key; from the target", Required: true, Validate: checkWord},
			{Name: "region", Usage: "the region of the bucket, such as eu-west-1; from the target", Required: true, Validate: checkRegion},
			{Name: "bucket", Usage: "the bucket's name", Required: true, Validate: checkBucket},
		},
		Examples: []cli.Example{
			{Args: "--profile staging --region eu-west-1 --bucket acme-releases --dry-run", Text: "See whether versioning is on"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			// --profile and --region on every call: a run never uses the profile
			// or region that happens to be current.
			a := cloudCLI{exec: run(), bin: "aws", where: []string{"--profile", v["profile"], "--region", v["region"]}}
			bucket := v["bucket"]
			return []engine.Step{
				engine.Limit(&shell.Step{
					StepName: "versioning",
					// --query with --output text prints just the one word. A bucket
					// that never had versioning has no Status: text output prints None.
					CheckArgv: a.argv("s3api", "get-bucket-versioning", "--bucket", bucket, "--query", "Status", "--output", "text"),
					// Only what the command prints says "not done"; an exit status
					// (an expired login, a bucket that isn't there) stops the run.
					DoneWhen:  func(out string) bool { return out == "Enabled" },
					ApplyArgv: a.argv("s3api", "put-bucket-versioning", "--bucket", bucket, "--versioning-configuration", "Status=Enabled"),
					Exec:      a.exec,
					// A change can take a moment to show in a read: the engine checks
					// again after the apply, and a check that says "not yet" is tried
					// again after a wait.
				}, engine.Limits{Attempts: 4, Wait: awsWait}),
			}, nil
		},
	}
}

var (
	regionRE = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
)

func checkRegion(s string) error {
	if !regionRE.MatchString(s) {
		return fmt.Errorf("%q is not a region such as eu-west-1", s)
	}
	return nil
}

func checkBucket(s string) error {
	if !bucketRE.MatchString(s) {
		return fmt.Errorf("%q is not a bucket name (3 to 63 lower-case letters, digits, . and -)", s)
	}
	return nil
}
