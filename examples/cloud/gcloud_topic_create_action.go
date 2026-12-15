package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
)

// zoidberg:action gcloud topic create

// gcloudTopicCreate creates a Pub/Sub topic.
func gcloudTopicCreate() cli.Action {
	return cli.Action{
		Name:  "create",
		Short: "Create a Pub/Sub topic",
		Params: []cli.Param{
			{Name: "project", Usage: "the project id, such as acme-prod; from the target", Required: true, Validate: checkProject},
			{Name: "topic", Usage: "the topic's name", Required: true, Validate: checkTopic},
		},
		Examples: []cli.Example{
			{Args: "--project acme-staging --topic releases --dry-run", Text: "See whether the topic exists"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			// --project on every call: a run never uses the project that
			// gcloud config happens to name.
			g := cloudCLI{exec: run(), bin: "gcloud", where: []string{"--project", v["project"]}}
			project, topic := v["project"], v["topic"]
			return []engine.Step{
				&cloudStep{
					name: "topic",
					doc: "check: gcloud pubsub topics list finds projects/" + project + "/topics/" + topic + "\n" +
						"apply: gcloud pubsub topics create " + topic,
					check: func(ctx context.Context) (bool, error) {
						// A list with a filter answers an empty string for "not there",
						// so a failure (no permission, no network) stays an error.
						// describe would fail the same way for both, and the check
						// would have to read the words of the error to tell them apart.
						full := "projects/" + project + "/topics/" + topic
						got, err := g.out(ctx, "pubsub", "topics", "list", "--filter=name="+full, "--format=value(name)")
						return slices.Contains(strings.Split(got, "\n"), full), err
					},
					apply: func(ctx context.Context) error {
						_, err := g.out(ctx, "pubsub", "topics", "create", topic, "--quiet")
						return err
					},
				},
			}, nil
		},
	}
}

var (
	projectRE = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	topicRE   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._~%+-]{2,254}$`)
)

func checkProject(s string) error {
	if !projectRE.MatchString(s) {
		return fmt.Errorf("%q is not a project id such as acme-prod", s)
	}
	return nil
}

func checkTopic(s string) error {
	if !topicRE.MatchString(s) {
		return fmt.Errorf("%q is not a topic name", s)
	}
	return nil
}
