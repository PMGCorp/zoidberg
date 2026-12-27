package main

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
)

// zoidberg:action kube deployment roll

// How often, and for how long, the process waits for the new pods to be
// available. A test sets them small.
var (
	rolloutPoll   = 5 * time.Second
	rolloutWithin = 5 * time.Minute
)

// kubeDeploymentRoll makes a Deployment run one image, and waits until its pods do.
func kubeDeploymentRoll() cli.Action {
	return cli.Action{
		Name:  "roll",
		Short: "Make a Deployment's first container run an image, creating the Deployment if it is not there, and wait until its pods are available",
		Params: []cli.Param{
			{Name: "context", Usage: "the kubectl context of the cluster; from the target", Required: true, Validate: checkWord},
			{Name: "namespace", Usage: "the namespace of the Deployment", Default: "default", Validate: checkWord},
			{Name: "name", Usage: "the Deployment's name", Required: true, Validate: checkWord},
			{Name: "image", Usage: "the image of the Deployment's first container, such as registry.k8s.io/pause:3.10", Required: true, Validate: checkImage},
		},
		Examples: []cli.Example{
			{Args: "--context staging --name web --image registry.k8s.io/pause:3.10 --dry-run", Text: "See what would change"},
			{Args: "--context staging --name web --image registry.k8s.io/pause:3.10", Text: "Create or update web, and wait for it"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			k := cloudCLI{exec: run(), bin: "kubectl", where: []string{"--context", v["context"], "--namespace", v["namespace"]}}
			name, image := v["name"], v["image"]
			return []engine.Step{
				&cloudStep{
					name: "deployment",
					doc: "check: kubectl get deployment " + name + ", the image of its first container is " + image + "\n" +
						"apply: kubectl create deployment " + name + " when there is none, or kubectl set image when there is",
					check: func(ctx context.Context) (bool, error) {
						// --ignore-not-found: a Deployment that is not there prints
						// nothing and exits 0, and any other failure stays an error.
						got, err := k.out(ctx, "get", "deployment", name, "--ignore-not-found",
							"-o", "jsonpath={.spec.template.spec.containers[0].image}")
						return got == image, err
					},
					apply: func(ctx context.Context) error {
						found, err := k.out(ctx, "get", "deployment", name, "--ignore-not-found", "-o", "name")
						if err != nil {
							return err
						}
						if found == "" {
							_, err = k.out(ctx, "create", "deployment", name, "--image", image)
						} else {
							// The first container, by its name: the one the check reads. "*="
							// would also overwrite a sidecar's image.
							var container string
							if container, err = k.out(ctx, "get", "deployment", name, "-o", "jsonpath={.spec.template.spec.containers[0].name}"); err == nil {
								_, err = k.out(ctx, "set", "image", "deployment/"+name, container+"="+image)
							}
						}
						return err
					},
				},
				// Not kubectl rollout status: it blocks inside one command, and its
				// exit code doesn't say whether it timed out or the rollout failed.
				// This reads the counts, and the engine waits and polls.
				engine.WaitUntilDone("rollout",
					"the Deployment's controller has seen its latest spec, and all its replicas are updated and available",
					func(ctx context.Context, env *engine.Env) (bool, error) {
						// --ignore-not-found: before the first apply (a dry run reads this
						// too) there is no Deployment to read, and that is "not yet".
						out, err := k.out(ctx, "get", "deployment", name, "--ignore-not-found", "-o",
							`jsonpath={.metadata.generation}{" "}{.status.observedGeneration}{" "}{.spec.replicas}{" "}{.status.updatedReplicas}{" "}{.status.availableReplicas}{" "}{.status.replicas}`)
						if err != nil || out == "" {
							env.Expected("Deployment "+name, "")
							return false, err
						}
						return rolledOut(env, out)
					}, engine.Limits{Poll: rolloutPoll, Within: rolloutWithin}),
			}, nil
		},
	}
}

// rolledOut reads "generation observedGeneration replicas updated available
// total", where a count kubectl leaves out (zero pods) is read as 0. The
// rollout is done when the controller has seen the latest spec, every wanted
// replica is updated and available, and the old replicas have been told to
// stop: a pod that is shutting down is not counted, so it may still be running.
func rolledOut(env *engine.Env, line string) (bool, error) {
	f := strings.Split(line, " ")
	if len(f) != 6 {
		return false, fmt.Errorf("unexpected rollout counts %q", line)
	}
	n := make([]int, len(f))
	for i, s := range f {
		if s == "" {
			continue
		}
		var err error
		if n[i], err = strconv.Atoi(s); err != nil {
			return false, fmt.Errorf("unexpected rollout counts %q", line)
		}
	}
	generation, observed, want, updated, available, total := n[0], n[1], n[2], n[3], n[4], n[5]
	// What it says when the answer is no: the first thing that is not there yet.
	switch {
	case observed < generation:
		env.Expected(fmt.Sprintf("the controller to have seen generation %d", generation), fmt.Sprintf("generation %d", observed))
	case updated != want || available != want:
		env.Expected(fmt.Sprintf("%d replicas updated and available", want), fmt.Sprintf("%d updated, %d available", updated, available))
	default:
		env.Expected(fmt.Sprintf("%d replicas in all", want), strconv.Itoa(total))
	}
	return observed >= generation && updated == want && available == want && total == want, nil
}

var (
	wordRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@:/-]{0,127}$`)
	imageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:@-]{0,254}$`)
)

func checkWord(s string) error {
	if !wordRE.MatchString(s) {
		return fmt.Errorf("%q is not a name (letters, digits and . _ @ : / -)", s)
	}
	return nil
}

func checkImage(s string) error {
	if !imageRE.MatchString(s) {
		return fmt.Errorf("%q is not an image reference such as registry.k8s.io/pause:3.10", s)
	}
	return nil
}
