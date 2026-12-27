package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/processtest"
	"github.com/PMGCorp/zoidberg/shell"
)

// world is the Kubernetes cluster, the AWS account and the Google Cloud project
// as the test's fake kubectl, aws and gcloud see them. It keeps state, so a
// step that does nothing, or a check that says done too soon, shows as a world
// in the wrong state. These are fakes: the real kubectl is run against a real
// API server by kind_test.go, and aws and gcloud are never run for real.
type world struct {
	mu sync.Mutex

	// the Deployment
	deployed      bool
	image         string // the first container, named pause
	sidecar       string // a second container, named side, when set
	notAvailable  int    // rollout reads that say "not yet" after a change
	unreachable   bool
	rolloutReads  int
	generation    int
	observed      int
	availableReps int

	// the bucket
	bucket      bool
	versioning  string // what get-bucket-versioning prints: "None" or "Enabled"
	staleReads  int    // reads after the change that still print the old answer
	denied      bool   // no permission
	putVersions int

	// the topic
	topics    []string
	listError bool

	log   []string // each change, in order
	calls [][]string
}

func (w *world) did(what string) { w.log = append(w.log, what) }

func (w *world) fake(argv []string) ([]byte, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, argv)
	ok := func(s string) ([]byte, []byte, error) { return []byte(s + "\n"), nil, nil }
	// What the real executor returns: an *ExitError that holds the stderr.
	fail := func(msg string) ([]byte, []byte, error) {
		return nil, []byte(msg), &shell.ExitError{Argv: argv, Code: 1, Stderr: []byte(msg)}
	}
	switch argv[0] {
	case "kubectl": // kubectl --context C --namespace N ...
		if w.unreachable {
			return fail("Unable to connect to the server: dial tcp 127.0.0.1:6443: connect: connection refused")
		}
		args := argv[5:]
		switch {
		case args[0] == "get" && slices.Contains(args, "name"):
			if w.deployed {
				return ok("deployment.apps/web")
			}
			return ok("")
		case args[0] == "get" && strings.Contains(strings.Join(args, " "), "containers[0].name"):
			return ok("pause")
		case args[0] == "get" && strings.Contains(strings.Join(args, " "), "containers[0].image"):
			if w.deployed {
				return ok(w.image)
			}
			return ok("") // --ignore-not-found: nothing, and exit 0
		case args[0] == "get": // the rollout counts
			if !w.deployed {
				if slices.Contains(args, "--ignore-not-found") {
					return ok("")
				}
				return fail(`Error from server (NotFound): deployments.apps "web" not found`)
			}
			if w.notAvailable > 0 {
				w.notAvailable--
				return ok("2 1 1 1 0 2")
			}
			return ok("2 2 1 1 1 1")
		case args[0] == "create":
			w.deployed, w.image, w.notAvailable = true, args[len(args)-1], 2
			w.did("create")
			return ok("deployment.apps/web created")
		case args[0] == "set":
			// CONTAINER=IMAGE changes that container, and "*" changes them all.
			container, image, _ := strings.Cut(args[len(args)-1], "=")
			if container == "pause" || container == "*" {
				w.image = image
			}
			if w.sidecar != "" && (container == "side" || container == "*") {
				w.sidecar = image
			}
			w.notAvailable = 2
			w.did("set image")
			return ok("deployment.apps/web image updated")
		}
	case "aws": // aws --profile P --region R ...
		args := argv[5:]
		if !w.bucket {
			return fail("An error occurred (NoSuchBucket) when calling the GetBucketVersioning operation: The specified bucket does not exist")
		}
		if w.denied {
			return fail("An error occurred (AccessDenied) when calling the GetBucketVersioning operation: Access Denied")
		}
		switch args[1] {
		case "get-bucket-versioning":
			if w.staleReads > 0 {
				w.staleReads--
				return ok("None")
			}
			return ok(w.versioning)
		case "put-bucket-versioning":
			w.putVersions++
			w.versioning, w.staleReads = "Enabled", 1
			w.did("put-bucket-versioning")
			return ok("")
		}
	case "gcloud": // gcloud --project P ...
		args := argv[3:]
		switch {
		case args[2] == "list":
			if w.listError {
				return fail("ERROR: (gcloud.pubsub.topics.list) PERMISSION_DENIED: The caller does not have permission")
			}
			want := strings.TrimPrefix(args[3], "--filter=name=")
			// A filter may match more than the one name (a pattern, a prefix).
			var found []string
			for _, t := range w.topics {
				if strings.HasPrefix(t, want) {
					found = append(found, t)
				}
			}
			return ok(strings.Join(found, "\n"))
		case args[2] == "create":
			w.topics = append(w.topics, "projects/"+argv[2]+"/topics/"+args[3])
			w.did("create topic")
			return ok("Created topic")
		}
	}
	return fail("unexpected call: " + strings.Join(argv, " "))
}

// use makes the actions run against w, and the rollout wait short.
func use(t *testing.T, w *world) {
	t.Helper()
	oldRun, oldPoll, oldWithin, oldWait := run, rolloutPoll, rolloutWithin, awsWait
	t.Cleanup(func() { run, rolloutPoll, rolloutWithin, awsWait = oldRun, oldPoll, oldWithin, oldWait })
	run = func() shell.Executor { return &shell.Fake{Func: w.fake} }
	rolloutPoll, rolloutWithin, awsWait = time.Millisecond, 5*time.Second, time.Millisecond
}

var kubeValues = cli.Values{"context": "staging", "name": "web", "image": "registry.k8s.io/pause:3.10"}

func TestKubeDeploymentIsCreatedWaitedForAndASecondRunChangesNothing(t *testing.T) {
	w := &world{}
	use(t, w)
	tool := processtest.New(t, kubeDeploymentRoll())

	// A dry run reads and changes nothing.
	tool.DryRun(kubeValues).AssertOK()
	if len(w.log) != 0 {
		t.Fatalf("a dry run changed %v", w.log)
	}

	res := tool.Run(kubeValues)
	res.AssertOK()
	res.AssertSteps("deployment applied", "rollout waiting", "rollout waited")
	if !slices.Equal(w.log, []string{"create"}) || w.image != kubeValues["image"] {
		t.Errorf("after the run: changes %v, image %q", w.log, w.image)
	}

	w.log = nil
	res = tool.Run(kubeValues)
	res.AssertOK()
	res.AssertSteps("deployment skipped", "rollout skipped")
	if len(w.log) != 0 {
		t.Errorf("a second run changed %v", w.log)
	}

	// Every call names the context and the namespace.
	for _, c := range w.calls {
		if !slices.Equal(c[:5], []string{"kubectl", "--context", "staging", "--namespace", "default"}) {
			t.Errorf("a call that does not start with the context and namespace: %v", c)
		}
	}
}

func TestKubeDeploymentWithAnotherImageIsUpdatedNotCreated(t *testing.T) {
	w := &world{deployed: true, image: "registry.k8s.io/pause:3.9"}
	use(t, w)
	res := processtest.New(t, kubeDeploymentRoll()).Run(kubeValues)
	res.AssertOK()
	if !slices.Equal(w.log, []string{"set image"}) || w.image != kubeValues["image"] {
		t.Errorf("after the run: changes %v, image %q", w.log, w.image)
	}
}

// The check reads the first container, so the apply changes that one by its
// name, and a sidecar keeps its own image.
func TestKubeDeploymentUpdateLeavesASidecarAlone(t *testing.T) {
	const sidecar = "registry.k8s.io/pause:3.8"
	w := &world{deployed: true, image: "registry.k8s.io/pause:3.9", sidecar: sidecar}
	use(t, w)
	processtest.New(t, kubeDeploymentRoll()).Run(kubeValues).AssertOK()
	if w.image != kubeValues["image"] || w.sidecar != sidecar {
		t.Errorf("after the run: first container %q, sidecar %q, want %q and %q", w.image, w.sidecar, kubeValues["image"], sidecar)
	}
}

// Exit 0 is not the proof, and neither is a failure: a cluster that can't be
// reached is an error, never "the Deployment is missing".
func TestKubeUnreachableClusterFailsAndChangesNothing(t *testing.T) {
	w := &world{unreachable: true}
	use(t, w)
	res := processtest.New(t, kubeDeploymentRoll()).Run(kubeValues)
	res.AssertFailed("deployment", "connection refused")
	if len(w.log) != 0 {
		t.Errorf("a run against an unreachable cluster changed %v", w.log)
	}
}

func TestKubeRolloutThatNeverFinishesFails(t *testing.T) {
	w := &world{deployed: true, image: kubeValues["image"], notAvailable: 1 << 30}
	use(t, w)
	rolloutWithin = 50 * time.Millisecond
	res := processtest.New(t, kubeDeploymentRoll()).Run(kubeValues)
	res.AssertSteps("deployment skipped", "rollout waiting", "rollout failed")
}

func TestRolledOut(t *testing.T) {
	for line, want := range map[string]bool{
		"2 2 1 1 1 1": true,
		"1 1 3 3 3 3": true,
		"2 1 1 1 1 1": false, // the controller has not seen the latest spec
		"2 2 1 0 0 1": false,
		"2 2 1 1 0 2": false, // an old pod is still there
		"2 2 1 1 1 2": false,
		"1 1 0   ":    true, // scaled to zero: the counts kubectl leaves out are 0
	} {
		got, err := rolledOut(nil, line)
		if err != nil || got != want {
			t.Errorf("rolledOut(%q) = %v, %v; want %v", line, got, err, want)
		}
	}
	if _, err := rolledOut(nil, "garbage"); err == nil {
		t.Error("garbage should be an error")
	}
}

var awsValues = cli.Values{"profile": "staging", "region": "eu-west-1", "bucket": "acme-releases"}

func TestAWSVersioningIsTurnedOnOnceAndAStaleReadIsWaitedOut(t *testing.T) {
	w := &world{bucket: true, versioning: "None"}
	use(t, w)
	tool := processtest.New(t, awsBucketVersion())

	res := tool.Run(awsValues)
	res.AssertOK()
	// The first read after the change still says None: the step is read again
	// after a wait, and only then is it done.
	res.AssertSteps("versioning retrying", "versioning applied")
	if w.putVersions != 1 {
		t.Errorf("versioning was put %d times", w.putVersions)
	}

	res = tool.Run(awsValues)
	res.AssertOK()
	res.AssertSteps("versioning skipped")
	if w.putVersions != 1 {
		t.Errorf("a second run put versioning again")
	}
	for _, c := range w.calls {
		if !slices.Equal(c[:5], []string{"aws", "--profile", "staging", "--region", "eu-west-1"}) {
			t.Errorf("a call that does not start with the profile and region: %v", c)
		}
	}
}

func TestAWSBucketThatDoesNotExistFailsAndAPermissionErrorIsNotNotDone(t *testing.T) {
	for name, w := range map[string]*world{
		"no bucket": {},
		"denied":    {bucket: true, denied: true},
	} {
		t.Run(name, func(t *testing.T) {
			use(t, w)
			res := processtest.New(t, awsBucketVersion()).Run(awsValues)
			res.AssertFailed("versioning", "exit status 1")
			if w.putVersions != 0 {
				t.Error("the apply ran after a check that could not read")
			}
		})
	}
}

var gcloudValues = cli.Values{"project": "acme-staging", "topic": "releases"}

func TestGcloudTopicIsCreatedOnceAndAFailedListIsNotAbsent(t *testing.T) {
	w := &world{}
	use(t, w)
	tool := processtest.New(t, gcloudTopicCreate())
	res := tool.Run(gcloudValues)
	res.AssertOK()
	res.AssertSteps("topic applied")
	res = tool.Run(gcloudValues)
	res.AssertOK()
	res.AssertSteps("topic skipped")
	if n := len(w.log); n != 1 {
		t.Errorf("changes were %v", w.log)
	}
	for _, c := range w.calls {
		if !slices.Equal(c[:3], []string{"gcloud", "--project", "acme-staging"}) {
			t.Errorf("a call that does not start with the project: %v", c)
		}
	}

	// A topic whose name only starts like it is not it: the whole line is compared.
	w = &world{topics: []string{"projects/acme-staging/topics/releases-old"}}
	use(t, w)
	processtest.New(t, gcloudTopicCreate()).Run(gcloudValues).AssertSteps("topic applied")
	// ... and the topic itself, with another that matches, is found.
	w = &world{topics: []string{"projects/acme-staging/topics/releases-old", "projects/acme-staging/topics/releases"}}
	use(t, w)
	processtest.New(t, gcloudTopicCreate()).Run(gcloudValues).AssertSteps("topic skipped")

	w = &world{listError: true}
	use(t, w)
	res = processtest.New(t, gcloudTopicCreate()).Run(gcloudValues)
	res.AssertFailed("topic", "PERMISSION_DENIED")
	if len(w.log) != 0 {
		t.Errorf("a failed list was read as absent: %v", w.log)
	}
}

func TestValidation(t *testing.T) {
	for _, bad := range []error{checkWord("-x"), checkWord("a b"), checkImage("Bad Image"), checkRegion("europe"), checkBucket("A"), checkProject("X"), checkTopic("1a")} {
		if bad == nil {
			t.Error("a bad value was accepted")
		}
	}
	for _, good := range []error{checkWord("kind-zoidberg"), checkImage("registry.k8s.io/pause:3.10"), checkRegion("eu-west-1"), checkBucket("acme-releases"), checkProject("acme-prod"), checkTopic("releases")} {
		if good != nil {
			t.Error(fmt.Sprint("a good value was refused: ", good))
		}
	}
}

// A CLI that isn't on the runner fails the step with what the shell says, and
// nothing is changed.
func TestACLIMissingFromTheRunnerIsAnError(t *testing.T) {
	_, err := cloudCLI{exec: shell.Exec{}, bin: "zoidberg-no-such-cli", where: []string{"--profile", "x"}}.out(t.Context(), "s3api")
	if err == nil || !strings.Contains(err.Error(), "zoidberg-no-such-cli") {
		t.Errorf("a missing CLI gave %v", err)
	}
}
