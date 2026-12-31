# Concepts

zoidberg is a Go library for turning an operational process into a command-line tool. You write
the process in Go, and the library gives it the parts that make it safe to run on production: a
check before every change, a saved position to resume from, a lock, a record of every run, and
the controls a team needs. This page is the model in one place. Each section links the guide that
goes into detail.

## A tool, and the shape of its commands

A tool is a Go program that calls `cli.New` with one or more systems. Its commands have one
shape:

```text
<tool> <system> <resource> <action>
```

A system is a thing you operate (`postgres`, `app`), a resource is a kind of thing in it (`role`,
`backup`), and an action is something you do to it (`create`, `restore`). A process is what a runbook
describes; an action is that process written in the tool, as an ordered list of steps. Because the command
line is built from the code, the code is the process, and `<tool> docs` prints the process as
Markdown that reads like a runbook. See [Getting started](getting-started.md) and
[Documenting an action](guides/documenting-actions.md).

## Steps: check, then apply

An action is an ordered list of steps. A step has two methods. `Check` says whether its effect
is already in place; `Apply` makes it happen. The run calls `Check` first and calls `Apply` only
when the check says the work is not done, and then calls `Check` again: a step is `applied` only
if its check now says done ([a check is the proof](guides/writing-actions.md#a-check-is-the-proof)).
A step that is already done is skipped, which is what
makes a process safe to run again, and safe to stop halfway. The contract, and how to keep it, is
in [Writing actions](guides/writing-actions.md).

You rarely write a step from scratch. Steps come ready-made for [files and PostgreSQL
roles](guides/ready-made-steps.md), and from [shell commands, SQL, HTTP requests and SSH
commands](guides/executors.md). [Script steps](guides/script-steps.md) wrap a script you already
have.

## Dry runs

`--dry-run` runs only the checks. It prints which steps would run and which would be skipped,
and for many steps what would change, and it changes nothing. The check commands do run, so they
must be read-only. With `--exit-code` a dry run exits 5 when anything would change, so a
scheduled job can tell when a system has drifted. See [Running from CI, cron and
bots](guides/ci-cron-and-bots.md).

A dry run runs every check against the system as it is now, before any step above has changed
it. So it can say `would-skip` for a step that the run then does: a restart whose check asks
whether the running service has the current configuration finds that it has, until the step
above writes a new one. When a `would-skip` comes after a `would-apply`, the dry run says so in
a `note:` on stderr, which names those steps.

## Outputs

A step can save a named output, such as the ID of something it created, and a later step can
read it. Outputs are kept with the run's state, so a resumed run still has them. See [Passing
data between steps](guides/parameters-and-data.md#passing-data-between-steps).

## Manual steps and gates

Not every step is automated, and a process can start as a runbook. A manual step shows an
instruction and waits for the operator to type `yes`. A gate shows what is about to happen and
asks before the run goes on. With no terminal to ask on, both stop the run at once instead of
waiting. Manual steps can be replaced one at a time by automated ones, and `<tool> runs report`
shows which manual step costs the most time. See [Manual steps and gates](guides/manual-steps.md)
and [Which manual step to automate next](guides/run-history.md#which-manual-step-to-automate-next).

## Parameters

An action can declare parameters. Each becomes a flag, is checked before any step runs, and gives
the action's steps their values. Different values of the parameters that name a run are a
different run, with its own state and lock; a parameter marked `SameRun` only adjusts a run. See
[Parameters](guides/parameters-and-data.md#parameters).

## State, locks and resume

A run saves its progress after every step, in a state directory (`--state-dir`, by default
`$XDG_STATE_HOME/<tool>`, or `~/.local/state/<tool>` when that is unset). If a run fails,
`--resume` skips the steps that were done and carries on from the one that failed (a step you fixed by hand can be [marked done](guides/run-history.md#a-step-you-fixed-by-hand) instead of checked again). The run remembers the build of the tool that started it, and a
`--resume` by another build says so. A second run of the same action, with the same values on the same target, while one is in
progress fails at once with a clear message, instead of interleaving with the first. A run with
other values is another run: what it must not run beside, the action says in `Touches`, below.

### Locking what an action changes

That lock is per action and values, so a `failover` and an `upgrade` of one database could still
run at once. An action can therefore say what it changes, in `Touches`, as `user create` of the
[PostgreSQL example](../examples/postgres) does for the two roles it changes:

```go
					Touches: []cli.Touch{{What: "role", Param: "name"}, {What: "role", Param: "role"}},
```

While one run holds a thing, any other run that touches it, of any action and any values, stops
before its first step with exit code 4, saying what is held, by which action, who started it and
when. This works for a run, `--resume`, `--revert`, `apply` and each target of a fleet, and what
the actions in `Uses` touch is held too. A dry run takes no lock.

- `{What: "database"}` is the database of the target; each target has its own.
- `{What: "role", Param: "name"}` is one role on the target, the one `--name` names. The parameter
  must be `Required` or have a `Default`, and values are compared without case.
- `{What: "dns-zone", AllTargets: true}` is one thing whatever the target. A fleet of two or more
  targets then needs `--concurrency 1`.

A name is lower-case letters, digits and hyphens, and two actions of a tool that use one name mean
one thing, so write it the same way in both: a misspelled name is another thing, and nothing can
tell. `<tool> docs` lists what each action locks. The thing is told apart by its name, value and
target name only. Two target names for one server are two things, runs without `--target` share
theirs whatever their parameters say, and only runs that use the same state store, and tools built
with a release that has these locks, see each other; a target's [`min_build`](guides/teams.md#keeping-builds-up-to-date)
keeps older builds out.

The lock lasts as long as the run's process. A run that changed something and did not end ok,
because it failed, was stopped, killed or parked, keeps nothing locked, but the next run that
touches the same thing says so: `note: postgres cluster failover (by ...) touched database and did
not finish`. `--undo-on-failure` takes the note away only when it undid every change, the failed
step changed nothing itself (its check failed, not its apply or the check after it, and its check
isn't its change, as [`check-is-apply`](guides/linting.md#check-is-apply) finds) and no step of
the run was retried. After a `--resume`, a note an earlier attempt left stays. A note goes when a run
of that action, target and values ends ok, an ok `--revert` included, or when the run it names is
abandoned, cleaned away or replaced.

`Touches` is also how a [revert](guides/rollback.md) finds newer runs, with other values or of another action,
whose change it might take away, and asks before it starts.

A lock keeps out the other runs of the tool, not the world. A step is checked and then applied,
and between the two, as between a dry run or `check` and the run, a person in a console, another
tool or a run with another state store can change the thing. Where that matters, make the apply
itself refuse to do harm: a conditional write, `IF NOT EXISTS`, a `WHERE` clause or an ETag.

## History and audit

Every run appends to an audit log: who started it, why (`--reason`), each step's result and how
the run ended. `<tool> runs` lists recent runs, `runs show` shows one run and the command that
resumes it, `runs watch` follows them on a full screen, and `--output markdown` writes it as a change record for a ticket. See [Run
history](guides/run-history.md) and [Automation](guides/automation.md).

## Targets

A target names an environment. The tool's targets file says what each one means: its settings,
references to its secrets, and what a run against it must do first. A target can ask before every
run, need a `--reason`, tell a webhook when a run starts and ends, allow runs only in maintenance
windows, and need an approved plan. Each target keeps its own state and lock. Secrets are never
written in the file, only references such as `env:NAME` or `op://vault/item/field`. See
[Targets](guides/targets.md) and [Secrets](guides/secrets.md).

## Plans, windows and rules

A [plan](guides/safe-production-changes.md#approved-plans) is a dry run saved to a file. Someone
other than its author approves it, and `apply` then runs that plan and nothing else. A [maintenance
window](guides/safe-production-changes.md#maintenance-windows) limits when a target can be
changed. [Rules](guides/teams.md#who-may-change-what) say who may run an action on a target, who
may approve a plan, and who may run outside a window. A target can also set `min_build`, the
oldest [build of the tool](guides/teams.md#keeping-builds-up-to-date) that may change it. A team that keeps its state in a bucket can put these rules in a [shared policy](guides/teams.md#a-policy-engineers-cant-edit) that the tool reads and engineers can't edit.

## Undoing a run

A step can say how to undo what it does, and `--revert RUN` runs those undos in reverse order for
the steps that run changed. An undo is an ordinary step, so it is safe to repeat and shows in a
dry run. See [Undoing a run](guides/rollback.md).

## Shared state

By default state lives on one machine. A team can keep state, locks and history in one S3 bucket
instead (AWS S3, MinIO, Cloudflare R2). Then two operators can't run the same action with the same
values on the same target at once (what it
[locks by `Touches`](#locking-what-an-action-changes) covers other values and other actions),
everyone sees everyone's runs, and a run one person started can be resumed by another. See [Sharing state between machines](guides/teams.md#sharing-state-between-machines).

## Fleets and inventories

`--targets 'web-*' --concurrency 4` runs one action on many targets. Each target's run is its own
run, with its own lock, state and rules, and the command ends with a summary of how each one
ended. A canary and a failure limit make a rollout safe, and `--resume --fleet` finishes one that
stopped. Targets can also come from a command the team owns, such as a cloud API or a script. See
[Fleets and inventories](guides/fleets-and-inventories.md).

## Testing

Package `processtest` runs an action inside a Go test the way its command runs it, in a temporary
state directory, with no real database, host or API. See [Testing a
process](guides/testing.md).

## Where to go next

- [Getting started](getting-started.md) writes a first tool.
- [How zoidberg compares](comparison.md) with Terraform, Ansible and the like.
- The [guides](README.md#guides) cover each part in depth.
