// Command cloud is the code of docs/guides/cloud-clis.md: kubectl, aws and
// gcloud as steps whose checks read the real state.
//
//	cloud kube deployment roll --context kind-zoidberg --name web --image registry.k8s.io/pause:3.10
//	cloud aws bucket version --profile prod --region eu-west-1 --bucket acme-releases
//	cloud gcloud topic create --project acme-prod --topic releases
//
// The kubectl action is run against a real API server (kind) by CI; the aws
// and gcloud ones are tested with fakes only. See the guide for what that does
// not prove.
package main

import (
	"os"

	"github.com/PMGCorp/zoidberg/cli"
)

const name = "cloud"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("kube"), and for resources, keyed by system and resource ("kube deployment").
// zoidberg never edits this file.
var descriptions = map[string]string{
	"kube":            "A Kubernetes cluster, through kubectl",
	"kube deployment": "A Deployment",
	"aws":             "An AWS account, through the aws CLI",
	"aws bucket":      "An S3 bucket",
	"gcloud":          "A Google Cloud project, through gcloud",
	"gcloud topic":    "A Pub/Sub topic",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
