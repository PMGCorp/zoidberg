//go:build kind

package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/processtest"
)

// This test runs kube deployment roll against a real Kubernetes API server, a
// kind cluster: the real kubectl, the real Deployment controller, real pods.
// It is not in the default test run (it needs a cluster, so it has a build tag).
// CI starts kind and runs it:
//
//	kind create cluster --name zoidberg
//	ZOIDBERG_KUBE_CONTEXT=kind-zoidberg go test -tags kind -run Kind ./examples/cloud
//
// What it does not prove: a managed cluster (EKS, GKE, AKS) with its own
// networking, storage, admission and permissions, or another kubectl version.

// kubectlRead is kubectl run by the test itself, not by the action: the test's
// own reading of the cluster, so a check that is wrong in the action can't also
// be wrong here.
func kubectlRead(t *testing.T, kubeContext string, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", append([]string{"--context", kubeContext}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestKindDeploymentRollOnARealCluster(t *testing.T) {
	kubeContext := os.Getenv("ZOIDBERG_KUBE_CONTEXT")
	if kubeContext == "" {
		t.Skip("ZOIDBERG_KUBE_CONTEXT names the kind cluster's kubectl context; it is not set")
	}
	const name = "zoidberg-roll"
	// Start from nothing, and leave nothing.
	remove := func() {
		kubectlRead(t, kubeContext, "delete", "deployment", name, "--ignore-not-found", "--wait=true")
	}
	remove()
	t.Cleanup(remove)

	oldPoll, oldWithin := rolloutPoll, rolloutWithin
	t.Cleanup(func() { rolloutPoll, rolloutWithin = oldPoll, oldWithin })
	rolloutPoll, rolloutWithin = time.Second, 3*time.Minute

	tool := processtest.New(t, kubeDeploymentRoll())
	values := func(image string) cli.Values {
		return cli.Values{"context": kubeContext, "name": name, "image": image}
	}
	// What the cluster says, read by the test.
	image := func() string {
		return kubectlRead(t, kubeContext, "get", "deployment", name, "-o", "jsonpath={.spec.template.spec.containers[0].image}")
	}
	available := func() string {
		return kubectlRead(t, kubeContext, "get", "deployment", name, "-o", "jsonpath={.status.availableReplicas}")
	}
	// The images of the pods that are not on their way out: a pod being deleted
	// (it has a deletionTimestamp) is not in the Deployment's counts, so the
	// rollout is done while it is still Terminating.
	podImages := func() string {
		out := kubectlRead(t, kubeContext, "get", "pods", "-l", "app="+name, "-o",
			`jsonpath={range .items[*]}{.metadata.deletionTimestamp}{"|"}{.spec.containers[0].image}{"\n"}{end}`)
		var images []string
		for line := range strings.SplitSeq(out, "\n") {
			if ts, image, _ := strings.Cut(line, "|"); ts == "" && image != "" {
				images = append(images, image)
			}
		}
		return strings.Join(images, " ")
	}

	const first, second = "registry.k8s.io/pause:3.10", "registry.k8s.io/pause:3.9"

	// A dry run says what it would do, and the cluster has nothing.
	res := tool.DryRun(values(first))
	res.AssertOK()
	res.AssertSteps("deployment would-apply", "rollout would-wait")
	if got := kubectlRead(t, kubeContext, "get", "deployments", "-o", "name"); strings.Contains(got, name) {
		t.Fatalf("a dry run created %q", got)
	}

	// The run creates it, and returns when its pod is available.
	res = tool.Run(values(first))
	res.AssertOK()
	res.AssertSteps("deployment applied", "rollout waiting", "rollout waited")
	if got := image(); got != first {
		t.Fatalf("the Deployment's image is %q, want %q", got, first)
	}
	if got := available(); got != "1" {
		t.Fatalf("availableReplicas is %q, want 1", got)
	}
	if got := podImages(); got != first {
		t.Fatalf("the pods run %q, want %q", got, first)
	}

	// A second run finds nothing to do.
	res = tool.Run(values(first))
	res.AssertOK()
	res.AssertSteps("deployment skipped", "rollout skipped")

	// Another image is a change of the same Deployment, and no pod of the old
	// image is left running when the run returns.
	res = tool.Run(values(second))
	res.AssertOK()
	res.AssertSteps("deployment applied", "rollout waiting", "rollout waited")
	if got := image(); got != second {
		t.Fatalf("the Deployment's image is %q, want %q", got, second)
	}
	if got := podImages(); got != second {
		t.Fatalf("the pods run %q, want %q: the run returned while a pod of the old image was still running", got, second)
	}

	// And that is also done on the second look.
	tool.Run(values(second)).AssertSteps("deployment skipped", "rollout skipped")
}
