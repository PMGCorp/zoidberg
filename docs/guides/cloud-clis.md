# Kubernetes, AWS and Google Cloud

`kubectl`, `aws` and `gcloud` are the tools your team already uses, so a step runs them. What
zoidberg adds is the check: a way to say what "done" means that is not "the command exited 0".
This guide shows one step for each CLI, in [`examples/cloud`](../../examples/cloud), and what goes
wrong when you write your own.

To see it work with no cluster or account, run its tests, which run the three steps against fakes:

```sh
go test ./examples/cloud
```

The [last section](#what-is-tested-and-what-isnt) runs the `kubectl` one against a real cluster.

## Exit 0 is not a check

`kubectl create deployment` exits 0 when the API server has *accepted* a Deployment: no pod need
be running. `aws s3api put-bucket-versioning` exits 0 when the request was accepted, and a read a
moment later may still say the old thing. A check that is "the command exits 0" passes on a
cluster that is down for the run's own change, or on one that isn't the cluster you meant.

So a check reads the state the change is for, and compares it with what you want:

- **Read the thing itself**, with the CLI's own filter: `kubectl get -o jsonpath=...`,
  `aws ... --query ... --output text`, `gcloud ... --format='value(...)'`. Not a `grep` of a table.
- **Name the place on every call.** `--context`, `--profile` and `--region`, `--project`: a run
  never uses whichever context, profile or project is current on the machine it runs on.
- **A failure is an error, not "not done".** If the check treated a `kubectl` that could not
  reach the cluster as "the Deployment is missing", the apply would create it again. So absence is
  an *answer* (`--ignore-not-found` prints nothing; a `list --filter` prints nothing), and
  anything the CLI fails with fails the step.

`shell.Step` says that in two fields. Left alone, its check reads any non-zero exit as "not
done", which is right for `test -f file` and wrong for a CLI that may be unable to reach its
API. Set either field and the check is strict: an exit that isn't listed in `NotDoneExit`, and a
command killed by a signal, fails the step with what the command printed on stderr, and no apply
runs, in a run, a dry run and a plan alike.

- `DoneWhen func(stdout string) bool` reads what a check that exited 0 printed (with the
  whitespace at its ends taken off): the step is done only if it returns true. This is for the usual
  case, a CLI that says "not there" by printing nothing, or `None`.
- `NotDoneExit []int` lists the exit codes that mean "not done", for a command that uses a code for
  that and nothing else: `grep -q` exits 1 for no match (and 2 for an error), `systemctl is-active`
  exits 3 for inactive, `diff` exits 1 for "differs" (and 2 for trouble). **These don't:**
  `aws` exits 254 for every error its service returns, a missing bucket, a missing permission and an
  expired login alike (253 is missing configuration), `kubectl` exits 1 for every failure, and `psql`
  exits 1, 2 or 3 for a failure (its own error, a lost connection, a script error) and 0 for a query
  that finds nothing. Listing such a code reads a failure as
  "not done", and the apply runs. For them, read a command that prints the answer (a `list` with a
  `--query` or `--filter`, `psql -Atc "select ..."`) and use `DoneWhen`.

A check that needs more than one command is the fallback: a step of Go functions over the same
[executor](executors.md), with this small helper (a test replaces the executor with a fake):

```go
// cloudCLI runs one CLI against one place. where holds the flags that name that
// place, such as --context, --profile and --project, and every call starts with
// them: a run never uses whichever context, profile or project is current.
type cloudCLI struct {
	exec  shell.Executor
	bin   string
	where []string
}

// argv is the command line for args: the CLI, the flags that name the place, then args.
func (c cloudCLI) argv(args ...string) []string {
	return append([]string{c.bin}, append(slices.Clone(c.where), args...)...)
}

// out runs the CLI with args and returns what it prints. A command that fails,
// for any reason, is an error and never "not done": a check that read an
// unreachable cluster as "the Deployment is missing" would create it again.
func (c cloudCLI) out(ctx context.Context, args ...string) (string, error) {
	stdout, stderr, err := c.exec.Run(ctx, c.bin, append(slices.Clone(c.where), args...)...)
	if err != nil {
		// A real command's error already holds its stderr; a runner's may not.
		if msg := strings.TrimSpace(string(stderr)); msg != "" && !strings.Contains(err.Error(), msg) {
			err = fmt.Errorf("%w: %s", err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", c.bin, args[0], err)
	}
	return strings.TrimSpace(string(stdout)), nil
}

```

## kubectl: a Deployment

The step makes the Deployment run an image. Its check reads the image the Deployment has; its
apply creates the Deployment, or changes the image of the one that is there. Its apply is two
commands (is there one? then create or set the image), which a `shell.Step`'s one `ApplyArgv` can't
be, so this one is a step of functions:

```go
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
```

That is the Deployment, and the pods are another thing. The next step reads the counts the
Deployment's controller keeps, and says the rollout is done when it has seen the latest spec and every
wanted replica is updated and available, and the old replicas have been told to stop (a pod that is
shutting down is not counted, so it may be running still: wait for it yourself if the next step
needs the old version gone). It has no apply: `engine.WaitUntilDone` takes a name, what it checks, the
check and `Poll` and `Within`, and the run waits for it, and fails if it takes too long ([Timeouts and
retries](timeouts-and-retries.md)):

```go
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
```

`kubectl rollout status` does the same in one blocking command, and that is why it isn't used:
its exit code doesn't say whether it timed out or the rollout failed, and the run can't show its
progress or stop it. A rollout that is stuck (an image that can't be pulled, a pod that crashes)
fails the step with "not done after 5m (61 checks): expected 3 replicas updated and available, found
3 updated, 2 available" (the check [says what it found](writing-actions.md#say-what-the-check-expected-and-found)):
how far it got, not why. `kubectl describe deployment NAME` and `kubectl get pods` say why.

## aws: the versioning of a bucket

`--query Status --output text` prints one word. A bucket that never had versioning has no `Status`,
and text output prints `None` for it, so the check is "prints `Enabled`" and nothing else counts as
done. A bucket that doesn't exist, or a profile that may not read it, is an error and the step
fails; this step turns versioning on and doesn't create buckets.

```go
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
```

## gcloud: a Pub/Sub topic

`gcloud pubsub topics describe` fails for a topic that isn't there *and* for a topic you may not
read, and only the words of its message tell them apart. A `list` with a `--filter` prints
nothing for "not there" and fails for anything else:

```go
&shell.Step{
	StepName: "topic",
	// A list with a filter prints nothing for "not there", so a
	// failure (no permission, no network) is not read as absent.
	// describe would fail the same way for both, and the check
	// would have to read the words of the error to tell them apart.
	CheckArgv: g.argv("pubsub", "topics", "list", "--filter=name=projects/"+project+"/topics/"+topic, "--format=value(name)"),
	DoneWhen: func(out string) bool {
		return slices.Contains(strings.Split(out, "\n"), "projects/"+project+"/topics/"+topic)
	},
	ApplyArgv: g.argv("pubsub", "topics", "create", topic, "--quiet"),
	Exec:      g.exec,
},
```

## Credentials are references

The CLIs find their credentials the way they do for you: `aws` reads the profile from its config
or the environment, `gcloud` the account that is logged in, `kubectl` the kubeconfig. A tool holds
none of them, and a target holds only the *names* (a context, a profile, a project) as
[settings](targets.md), so a run is recorded with the names and never a key. If a CLI needs a
token in its environment, give the step a reference to it and not the token, as
[Secrets](secrets.md) shows; never pass a key as a parameter, because parameters are written to the
audit log.

## What goes wrong

- **Eventual consistency.** An apply that was accepted may not show in a read for a moment (IAM,
  S3 settings, a DNS record), and a rollout takes as long as the pods take. After an apply, the
  engine checks the step again and fails it if the check still says "not done" (verify-after-apply); `Attempts`
  and `Wait` read again a few times, for a change that shows in seconds, as the `aws` step above does, and
  `Poll` and `Within` wait for one that takes minutes, as the rollout does.
  See [Timeouts and retries](timeouts-and-retries.md).
- **Text or JSON.** `--output text` and `jsonpath` print one value for a check, and an empty value for a
  field that isn't there (`None` for `aws`): choose what "missing" prints and compare it, never
  parse a table. When a check needs more than one field, or a list, read JSON and decode it in Go
  (`kubectl get -o json`, `aws --output json`, `gcloud --format=json`): the rollout step above reads six
  numbers by `jsonpath` and splits them, and a missing count is read as 0.
- **Pagination.** `aws`, `gcloud` and `kubectl get` return every item unless you ask for less
  (`--max-items`, `--page-size`, `--limit`, `--no-paginate`), so don't, in a check, and prefer a filter
  that names the one thing, as the `gcloud` step does, to reading a list and searching it.
- **A CLI that isn't on the runner.** A command that can't be found fails the step with the shell's
  error before anything is changed, and the apply never runs. Put the CLIs in the image the runs happen
  in, and have the same versions there as on your machine: `kubectl` may be one minor version
  away from the cluster's API server, no more.

## What is tested, and what isn't

- **kubectl: a real API server.** `kind_test.go` runs the Deployment action against a
  [kind](https://kind.sigs.k8s.io/) cluster: the real `kubectl`, the real Deployment controller
  and real pods. A dry run changes nothing, the run creates the Deployment and returns when its pod
  is available, a second run finds nothing to do, another image replaces the pod, and the test
  reads the cluster *itself* (not through the action) to say that all of that is so. The CI job `kubernetes` runs it; it
  is not a required check. To run it yourself:

  ```sh
  kind create cluster --name zoidberg
  ZOIDBERG_KUBE_CONTEXT=kind-zoidberg go test -tags kind -run Kind ./examples/cloud
  ```

  The action itself, with `--dry-run` first, on the cluster you just made (its context is
  `kind-zoidberg`). A dry run still runs `kubectl` against that context, to read what is there; it
  changes nothing, and it needs a cluster:

  ```sh
  go run ./examples/cloud kube deployment roll --context kind-zoidberg --name web --image registry.k8s.io/pause:3.10 --dry-run
  ```

  A dry run says what a run would do from what it reads now: for a new image on a Deployment that
  is already rolled out it says `would-apply deployment` and `would-skip rollout`, because it
  can't know the rollout will start until the apply has been made, and a real run waits for it.
  When you are done with the cluster:

  ```sh
  kind delete cluster --name zoidberg
  ```

- **aws and gcloud: fakes only.** The tests in `cloud_test.go` run the steps against a fake that keeps state
  ([Testing](testing.md)). They prove the steps' logic (a second run changes nothing, a failed read
  is an error, a stale read is read again), and that the fake says what the CLI's documentation says; they
  don't prove the CLI says so. An emulator such as LocalStack would not change that
  much: it would be one more large dependency whose answers are the emulator's, so a green run would say
  less than it seems to, and nothing about `gcloud`.
- **Not proved by any of this:** a managed cluster (EKS, GKE, AKS) with its own networking, storage,
  admission and identity; IAM, that is, whether the account a run uses may do what the step asks;
  any real call to AWS or Google Cloud; a `kubectl` or a Kubernetes of another version than the one
  CI used. Run a new action with `--dry-run` against a staging account first, and see [Safe production
  changes](safe-production-changes.md).
