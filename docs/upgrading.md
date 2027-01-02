# Upgrading

What each release breaks or needs when a tool built with zoidberg moves to it. Releases are
listed newest first; to skip versions, go through each section between yours and the new one.

To upgrade a tool, from its module:

```sh
go get github.com/PMGCorp/zoidberg@latest   # or the version you're moving to
go mod tidy
go run . docs > DOCS.md   # if the tool keeps generated docs
go test ./...
```

Runs that a tool started before an upgrade can be continued with `--resume` after it: every
release so far reads the state and audit files the earlier ones wrote. The exceptions are
listed below. What zoidberg promises not to break, and how a break is announced
(`**Breaking:**` below), is in [Stability](stability.md).

## Unreleased

**Changed:** the commands that messages print carry what the target asks of them, so that they run as printed, with `WHY` for you to fill in. On a target with `require_reason` they have `--reason WHY`. On a target with `require_plan` a revert is printed as the plan of that revert, and the commands that approve and apply it, and `runs` and `runs resume-due` continue a run that applied a plan with `apply FILE --resume`. `--abandon` is always printed with `--reason WHY`, which it needs. No rule changed.

**Changed:** a revert that stops at a manual undo with nobody to ask says how to go on: run the same command with `--resume` from a terminal, or, when it was resumed already or has nothing to resume yet, run it again from one.

**Changed:** when a revert can't undo a step because the action has no step of that name now (it may have been renamed), it says so. It said the step had no undo. The text is also the `error` of that `not-undone` step in `--output json`, and what the history and the change record keep.

**Changed:** `apply FILE` of a plan that didn't finish, whose run's state is gone, says to make a new plan. It said to run `apply FILE --resume`, which was refused.

**Changed:** `--help` of an action that has parameters lists them first, under `Flags of this action:`, and the flags every action takes after them, under `Flags of every action:`. The flags are the same.

**Changed:** when `zoidberg new` or `zoidberg record` is given an action the project already has, the refusal says how to make it again: move its file out of the project and run the same command. Nothing writes over the file.

**Changed:** `zoidberg new --from` a script that can't be imported now says every line that is in the way at once, each on a line of its own with its first reason, in the order of the script. It said one, and the next on the next try.

**Changed:** `zoidberg new --from` a script no longer makes a step of a line that only checks for a value (`: "${X:?}"`) whose parameter is required anyway: its message goes in the flag's help, and the import says which line it left out. It stays a step where that would not be the same or would lose something, as when a line above it may change the value or it has a comment ([when](guides/from-a-script.md#variables-become-parameters)), and is then named after its comment, or else `check-x`, not `step-1`. Actions already imported don't change.

**Changed:** `--unlock` on an S3 store now breaks the lock of a run that renews it at that moment. It said the lock "changed while it was being unlocked", yet had already cut the run off, and left the lock and no line in the history. When `--unlock` can't finish after cutting a run off, or the store's answer leaves it unknown whether it did, its message now says which and the history records it.

**Changed:** a `--revert` on an S3 store that stops answering while the revert, holding its locks, looks at the history again now says that the store didn't answer, that nothing was applied and that its lock may be left, and exits 1. It could end with "the lock was lost" and exit 4.

**Changed:** a run on an S3 store whose lock is lost while its state is being written now says that the lock was lost, as does its line in the history, and exits 4. It could say "context canceled" and exit 1.

## v0.31.0

This release mostly fixes. What each exit code means stays the same, but some commands now end with another one than before, and a script that reverts runs can now be stopped by a question (exit 3) where it ran through. The entries below say which commands changed: check a script that acts on exit codes against them.

**Changed:** the command printed after a failed `--undo-on-failure`, `--revert RUN --resume`, now works on a target with `confirm: true`: it asks that question and goes on with the undo. It was refused with exit 2, as if the steps had changed. A parked undo that `--undo-on-failure` started now names that command too.

**Changed:** on a target with `require_plan`, where `--revert RUN --resume` is refused, what is printed after a failed `--undo-on-failure` is the plan of a new revert, which leaves alone what is undone already. For a parked undo it is `--abandon` and then that plan, and the wait starts again. The refusal over a parked run or revert that a plan started names `apply FILE --resume`, and for a run also `--abandon` and the plan of its revert.

**Changed:** a revert of an older run that takes the state of a newer run which didn't finish now says so, and names that run: it can't be resumed any more. It said nothing.

**Changed:** where `runs resume-due` meets a gate, it prints the command that resumes the run by hand with `--yes`. It said to rerun with `--yes`, which `resume-due` doesn't have.

**Changed:** `runs` and `runs watch` refuse a `--result` no run can have, with exit 2 and the list of results, as `runs export` does. `runs` printed `no runs` and exited 0. The list now has `dry-run`, the result of a dry run that made a credential, which `runs export` refused.

**Changed:** `--revert` of a run of an action that declares `Touches` now asks before it starts when a newer run, with other values or of another action, changed the same thing and that change is still there: see [Newest first](guides/rollback.md). It undid the earlier run without a word, which could take the newer change away. **A script that reverts such an action without `--yes` can now stop with exit 3, with nothing changed.** `--undo-on-failure` doesn't undo over a newer change, also with `--yes`: the run ends failed and says which run is newer. A `--revert` also exits 1, also with `--yes`, when it can't read another run's history that may matter. And a revert of a failed run, of any action, now leaves that run to be resumed with `--resume` until it starts its first undo, that undo's check included (so a check that fails ends it too): stopped before then, at this question, at the target's `confirm` or at a manual step, or with no step it can undo, it leaves the run as it was. It replaced the run's state as it started, and the run couldn't be resumed. Applying the plan of a revert still does: it replaces the state as `apply` starts, which also ends the park of a parked run.

**Changed:** a revert of a parked run whose first undo is a manual step now ends the park when that step is answered yes. The park stayed until a later step ran, so a revert that stopped in between left `--resume` of the run to skip, as done, a step that had been undone by hand.

**Changed:** `--revert RUN --resume` of a revert that left a step not undone now exits 1 and names the step, as the revert did. It exited 0.

**Changed:** the command `runs show` and `runs watch` print to continue a stopped revert now has `--revert RUN` in it. Run as printed before, it was refused. A new run refused over a parked revert names that command too.

**Changed:** taking a lock in a shared store now ends by itself when the store doesn't answer within half the lock's lifetime (1 minute with the defaults). The run exits 1 with "the store didn't answer", and says when the lock may be left. It waited until someone stopped it, and an answer that came after that minute ended the run as a lost lock (exit 4). In a fleet, a lock that isn't answered stops the rollout: the targets that haven't started are `not-started`.

**Changed:** every other request to a shared store now ends by itself too: after a minute in which nothing is sent or received, it fails with "the store didn't answer within 1m0s" and is not tried again. It waited until someone stopped it. A transfer that keeps moving is not cut off. The end of an upload waits in buffers where it can't be seen moving, so the store's answer to a large one is waited for longer than the minute, by the time the upload (up to 2 MiB of it) takes at 4 KiB a second. A link slower than that can still fail at the end of a large upload. A run whose state can't be saved exits as it does when the store answers with an error, and in a fleet stops the rollout, as does a state that can't be read. `apply` that gets no answer for the state of an earlier run now ends; it doesn't replace a state it couldn't read this way. `runs` and `runs export` end at the first log the store doesn't answer for; the export says its file isn't complete, names the logs it lacks and exits 1.

**Changed:** a command that can't let go of its lock in a shared store now says so on stderr: `warning: letting go of lock ... its lock may be left`, with how long until it lapses. It said nothing, and the next run found the target locked. The exit code is unchanged.

**Changed:** a fleet that a rule or its store stops after every target has started no longer says `the rest weren't started`, and its `fleet` event has no `stopped` field then.

**Changed:** an error marked with `engine.NoRetry` is no longer tried again when the call that returned it had run past the step's timeout. It was, up to the step's `Attempts`, so a change that hung could be made again. It shows in steps of your own that have a timeout and attempts and return `engine.NoRetry`. An HTTP or script step is affected only when its time runs out after the request or the script has ended, while its outputs are being read.

**Changed:** `--revert` of a run is no longer refused for good after a later run of the same steps. A later run stands in the way only while its change is still there in a step the revert would undo: not for a change a revert has undone since, nor for a step with no undo. The refusal names the newest run in the way, and says when another has to be reverted first.

**Changed:** a revert that left a step not undone, which exits 1, is no longer listed as `ok`. `runs`, `runs show`, `runs watch` and `runs export` give its result as `not-undone`, also for runs recorded before, so a script that picks `result == "ok"` no longer gets it, and `--result not-undone` lists them. The webhook said `failed` before and still does. `runs show` of the run it reverted says `undone by` only for a revert that ended `ok`: one that failed or ended `not-undone` is listed as `revert tried`, with how it ended, also in the change record. `reverted_by` in the JSON still names them all.

**Changed:** a dry run that says `would-skip` for a step after one that would apply now adds a `note:` on stderr naming those steps: they were judged before the ones above ran, so the run may do them. Once for a fleet. Exit codes and stdout are unchanged.

**Changed:** the message of the `check-is-apply` lint finding says when it is a mistake and what to do for a step that only looks. A script that matched the old words `so the check makes the change` no longer finds them; the rule's name is the same.

**Changed:** `--revert` that can't read the run's history exits 1, as `apply` does. It exited 2, the code for a wrong command line.

**Changed:** the diagrams in `<tool> docs` now say `has an undo` for a step that undoes itself, instead of `undo:` with the step's own name, and the legend on every page explains it. The legend also tells a manual step and a gate by what the diagram says on them, `by hand` and `asks a person`, instead of by their shapes. A tool's committed `DOCS.md` no longer matches the code after the upgrade, so `docs --check` fails: the `TestDocs` that `zoidberg init` writes fails in `go test ./...` until you regenerate the file once, with `go run . docs > DOCS.md`.

**Changed:** `runs resume-due` goes on with a parked revert, which it refused with exit 2 on every call. And a resume of a parked run or revert that stops at a question before it gets past the park leaves it parked: it stopped being parked, and `resume-due` no longer took it up.

**Changed:** when a step of a run fails or is refused, and `--resume` can go on from there, the error printed after `Error:` has one more line saying so; a resume that fails again and a fleet's runs don't print it. The `error` of the `end` event in JSON is unchanged.

**Changed:** the questions a run asks say `Type yes or y`, since `y` was already accepted. A script that waits for the old words no longer finds them.

**New:** `zoidberg version` prints what `zoidberg --version` does.

**Changed, for programs that use the `engine` package:** `engine.RunChanges.Later` lists only the later runs whose change is still there; it also listed those a revert has undone since. `engine.StepError` has one more `Phase`, `record`: a revert's manual undo was done, and the answer couldn't be saved.

## v0.30.1

This release only fixes. Some commands now end with another exit code than before, where the old one was wrong. What each code means stays the same, and the entries below say which commands changed. A script that acts on these exit codes should be checked against them.

**Changed:** `apply` that can't read the run's history says so and to try again, and exits 1. For a plan of a revert it said to make a new plan and exited 8.

**Changed:** when Ctrl-C (SIGINT), SIGTERM or SIGHUP follows a lost lock inside an `--undo-on-failure` undo, the undo's end message on the webhook says `interrupted`, `terminated` or `hangup`, as the exit code does. It said `locked`.

**Changed:** a run stopped by Ctrl-C or SIGTERM while it takes a lock in a shared store, or whose write of that lock fails, no longer leaves the lock behind. A stopped run waits up to 3 seconds for the store's answer about the one lock it was taking, and lets it go. When the store doesn't answer, the error says the lock may be left, and for how long.

**Changed:** a lock in a shared store is trusted from the moment the run started to write it. When the store took more than a minute to answer, the run now stops as for a lost lock (exit 4) and lets the lock go. It could go on, and when the answer was about two minutes late, a second run could believe it held the same lock too.

**Changed:** a revert reads the run's history again once it holds the lock. When the run went on or ended while the revert was starting, it now undoes nothing and exits 4 (`locked`): run it again. It undid only what it had first read, and exited 0. When another run changed the same things in that moment, it is refused as it would be a moment later, and a plan of a revert is refused (exit 8). The same holds for `--undo-on-failure`, whose exit code stays the failure's own.

**Changed:** a target's webhook that answers with a 301, 302 or 303 redirect no longer counts as sent: the run warns, and the redirect is not followed. It was followed as a GET without the message. Give the target the URL the receiver redirects to. A 307 or 308 to the same host is followed, as before.

**Changed:** a lock lost just as `--undo-on-failure` starts to undo now ends the run with exit 4 (`locked`) and says so. It exited 1 with `context canceled`.

**Changed:** a run that fails at a step whose check is its change ([`check-is-apply`](guides/linting.md#check-is-apply)) leaves the `did not finish` note on what its action [locks](concepts.md#locking-what-an-action-changes), and `--undo-on-failure` keeps it.

**Changed:** a revert, its dry run and `--undo-on-failure` also name a manual step that was answered no, part of which may have been done, and no longer say `changed nothing` of such a run. A step that failed and that a resume then found done is no longer called failed: they say the run may have done it itself.

**Changed:** a revert of a run that was killed names the step it may have left half done, and its dry run no longer says `changed nothing` of it. A revert of a run that is still going and has finished no step exits 4 (`locked`); it exited 0. After a kill, a step that a later resume failed at without applying it is no longer said to have failed and maybe changed something.

## v0.30.0

**Needs:** `canary-wait` is a flag of every action now, so an action with a parameter of that name is refused when the tool starts: rename the parameter.

**New:** a fleet can [wait after its canary](guides/fleets-and-inventories.md#waiting-after-the-canary): `--canary-wait 10m` waits, reads the canary's checks again and starts the other targets only if they still say done. `--output json` gains a `fleet-wait` event. Nothing changes without the flag.

**Changed:** a run that loses a lock on something its action [locks](concepts.md#locking-what-an-action-changes), or on an action it uses, exits 4 (`locked`), not 130 (`interrupted`) or 1, when no signal stopped it, also when the lock is lost while the run is still taking its others. In a fleet it no longer stops the other targets by itself: it counts as that target's failure.

**Changed:** a revert, its dry run and `--undo-on-failure` name a step that failed and may have changed something, also when no other step did anything: see [Rollback](guides/rollback.md). A failed step's line in the audit log gains `not_applied`, for a step that failed before its change began. A script that compares these outputs whole will see the new words.

**Changed:** a stable part marked `Deprecated:` in one release may be removed in the next minor release. v0.29.0 promised at least four weeks between the two. No stable part is removed in this release. See [Stability](stability.md#how-a-break-is-announced).

## v0.29.0

**Changed:** releases now come about every two to four days, not at most one minor every four weeks. You can stay on a version and skip the ones between. A stable part is still removed only when you have had four weeks' notice: see [Releases](stability.md#releases).

**New:** a script step can [undo itself](guides/script-steps.md#undoing-a-script-step): `engine.Undo(s, s.UndoStep())` runs the same script with the words `check-undone` and `undo`. `check` and `apply` are as before, and nothing changes for a tool that doesn't call `UndoStep`.

**New:** a check that says not done can [say what it expected and found](guides/writing-actions.md#say-what-the-check-expected-and-found), with `env.Expected`: "expected 3 replicas ready, found 2" where a run said only "not done after 10m". Events, history lines and `check --output json` gain `expected` and `found`, and `engine.NotDoneError` gains `Expected` and `Found`. A step that doesn't call it prints what it printed before; no change is needed. An older build reads a history that has the fields and doesn't show them; a failed step's words are also part of its error text, so it does show those.

**New:** `processtest` has `AssertSafeToRepeat`, one call that checks [an action is safe to run again](guides/testing.md#testing-a-whole-action): two dry runs, a run, its revert and a run again. It is an addition; no test needs a change.

**New:** `runs show` says [how long a run took](guides/run-history.md), in all and on each step's line, and so do the change record and `runs watch`. `elapsed_seconds` in `runs`, `runs show` and `runs export` is now there for every run that started, not only for one with a recovery time (except one whose clock stepped back and that had none). A run with a recovery time no longer counts another person's later answer, or a later abandon.

**Changed:** the `Took` column of a change record is now the step's time. A retried or handed-off step's whole time is on the line that ended it, and lines that are waiting, retrying, skipped or done in an earlier attempt have none.

**New:** a target with `"webhook_format": "slack"` or `"teams"` sends its webhook [messages that the channel shows](guides/targets.md#messages-in-slack-and-teams), with no relay; without it, nothing changes. An older build of your tool refuses a targets file that has the key (exit code 2, `unknown object member name "webhook_format"`), and refuses a shared policy that has it, so upgrade every build that reads that file or policy before you add it.

**New:** an action can say what it changes, with `cli.Action.Touches`, such as `[]cli.Touch{{What: "database"}}`, and only one run holds that thing at a time, whichever action or values, in a local store and in S3: see [Locking what an action changes](concepts.md#locking-what-an-action-changes). A tool that declares nothing behaves as before. When you add it to a tool, know that:

- an older build of your tool takes no such lock and is not kept out. Set the targets' `min_build` to the first version of your tool that has the declarations;
- a run started before still resumes, and takes the locks when it does;
- its exit code 4, and `<tool> docs`, now say what is locked.

`engine.ScopeUses` is new beside `ScopeProcess`: every use a step is inside, with the values it was given.

**New:** `runs show` says in a `now` line what a run that isn't over is doing (running and at which step, stopped, or waiting for a person), and lists the steps a run didn't reach as `not started`. `--output json` and `markdown` are unchanged.

**New:** `runs watch` shows the runs on a full screen that reads them again, and one run's steps, with vim keys and arrows: see [Watching runs](guides/run-history.md#watching-runs). It changes nothing. A tool that uses it needs no change.

**New:** the tool says which steps a revert would leave as changed, before anything changes: see [Rollback](guides/rollback.md). For an action with an undo on some steps only, a dry run adds a `note:` line on stderr, a gate that shows the plan adds a last line (in `--output json`, in the `ask` event's `text`), and `plan show` adds a line after the steps. For an action with no undo at all, `plan show` says so, and for a plan whose steps are no longer your tool's, that it can't tell which steps have no undo. A run with `--undo-on-failure` says at its start what the flag would leave. A script that compares these outputs whole will see the new lines.

## v0.28.3

**Fixed:** with a history shared in S3, a run waiting for a confirmation could miss a `runs confirm` or `runs decline` from a machine whose clock was behind, since v0.15.0: if that clock was behind by more than the time since the run had started, the run did not see the answer, waited out its time and gave up.

**Fixed:** with a history shared in S3, a run that went on from another machine could be shown wrong when the clocks disagreed, since v0.10.0: resumed from a machine whose clock was behind, it could still show as failed, under the wrong person and reason, though it ended ok, and abandoned from one, as still parked. `runs`, `runs show`, `runs export` and `rot` were all affected. Each invocation's object in the bucket is now named after the run's last one, so a run's lines are read in the order they happened, at the cost of one listing request (`s3:ListBucket`, already needed) each time a run is started, resumed, confirmed or abandoned. A decline given with `runs decline` also shows as what stopped the run, in local stores too, where it could show as "waiting for" the person who had declined.

Histories already written read as before, except in a local store that a machine whose clock was behind wrote to: a decline given from it now shows its reason, and a run it added to, such as one it resumed or declined, is no longer left out of `--since` and `--limit`. It still is where that machine has since started, or been refused, another run of the same action. A tool on an earlier release that resumes a run from a clock behind still puts it out of order, so upgrade each tool that writes to the bucket. The order between different runs, as `runs` lists them, still goes by the clock of each machine.

## v0.28.2

**Fixed:** part of a credential made for a run, such as a `vault-lease:` value, could show after a cut in an SSH or shell step, in every release since v0.15.0. An SSH command's error keeps the first 512 bytes of its stderr, and SSH and shell commands keep the first 1 MiB of each of their output and stderr; a cut through a credential that a step had fetched left part of it in the error, and so in the events and the history, or in the printed output. This reached `sshexec` and `shell` steps, and steps of your own that return an error from `sshexec.Client` or `shell.Exec`. A history already written keeps what it has, and so does its copy in a shared bucket, as do saved events and output: such a credential was revoked when its run ended, but check the lease in Vault if the history says `credential-not-revoked`, and some, such as an AWS STS session, work until they expire. What `Run` returns and an `ExitError`'s `Stderr` are still what the command wrote, so a step of your own that prints them or puts them in its own error isn't covered. The one exception is a `shell.Step` with `Secrets`, whose `Stderr` already had its secrets taken out and now has the run's credentials taken out too.

**Fixed:** three faults around an output that a step refuses. A script step whose apply succeeded and whose output was then refused was tried again if the step had `Attempts` above one, and could make its change again, since v0.4.0; it is now not tried again, as an HTTP step isn't. A script step set the outputs before the one it refused, since v0.2.0; it now sets all of them or none. An HTTP step with a secret of only white space, such as a line end, could refuse an ordinary value holding a `+` or `%20` and report a failure though the request had succeeded, since v0.6.0; such a secret is now looked for only as it is, as a script step does. If a script step was tried again after its output was refused (the history shows `retrying` with that error), check that its change wasn't made twice.

## v0.28.1

**Fixed:** part of a `vault-lease:` value could show in an error, and so in the history, in every release since v0.15.0: a script step keeps the end of a failed script's stderr, and an HTTP step the start of a server's answer, and the cut could go through a credential that another step had fetched. A history already written keeps what it has, and so does its copy in a shared bucket: such a credential was revoked when its run ended, but check the lease in Vault if the history says `credential-not-revoked`, and some, such as an AWS STS session, work until they expire. For the same reason an HTTP or script step now refuses an output that holds a password, secret, token or key, of 8 characters or more, of a credential made for the run for another step, so a step that saved one fails where it passed before.

**Fixed:** a script step could save a secret in an output, which the state file holds as plain text, in every release since v0.2.0. A secret with a newline or other white space around it, which a `KEY=VALUE` line can't hold whole, was saved without it, and so was a secret written escaped or in another case. Such an output is now refused, so a script that set one fails where it passed before: output a secret reference instead. A state file already written keeps what it has, and so does its copy in a shared bucket. A finished run's outputs are removed, and a new run without `--resume` replaces the state of one that didn't finish. If an unfinished run saved a secret, replace the secret if others could read the file, and don't resume that run, which would pass the value on.

## v0.28.0

**New, nothing to change:** a confirmation can show a number measured when it asks. `sqlstep.Value` reads one value with a query, with `sqlexec`, `mysqlexec`, `mssqlexec` or the `Fake` (its `ValueFunc`), and `Measured: engine.TextFrom(...)` on an `engine.Gate` shows it. See [Reading a value](guides/sql.md#reading-a-value).

**New, nothing to change:** an `azure-kv:` secret reference reads a secret from Azure Key Vault with `az`, anywhere a `vault:` reference goes: `azure-kv:acme-ops/prod-pgops#password` for a key of a JSON secret, `azure-kv:acme-ops/prod-webhook` for the whole secret, and `/VERSION` after the name for a version other than the latest. `secret.IsRef`, `secret.RequireRef` and the targets file accept it. See [Secrets in Azure Key Vault](guides/secrets.md#secrets-in-azure-key-vault).

**Fixed:** a run made while the computer's clock was set back (a time sync, a virtual machine waking up) could be listed as `unfinished` though it had ended, or show the wrong result, failed step, person or reason. The order the audit lines were written in now says how a run went, not their times; only an answer someone else gave with `confirm` is still placed by its time. A run never ends before it started: where the clock went back, its end is the latest time on its lines, so the time it took can show shorter than it was, and a change record leaves "Took" blank for that step. Nothing is written differently, and a log whose times are in order reads as before.

**Fixed:** all or part of a `vault-lease:` value could show, in every release since v0.15.0:

- in what a step said it would change, on a gate's question, in a dry run, in the events and in a plan file: part of a value that a line or line-count limit cut through, and a value of several lines whole on the question and, indented, in the events;
- in a failed check's error on a gate's question, for a value of several lines;
- in a step's error, the events, the history and the run's output, for a value with CRLF line ends, and for one with a line end or other white space around it where the text was trimmed.

A secret with white space around it is now also taken out without it wherever a `script`, `shell` or `httpexec` step or the webhook redacts, whatever kind of reference it came from, so a little more can show as `[redacted]`. An `httpexec` output that holds such a secret trimmed is now refused, as one that holds it whole already was.

Plan files, event logs and audit logs that are already written keep what they have. If one holds a value, delete it or take the value out before sharing it, and make a plan again. A run revokes its credentials when it ends, but check the lease in Vault if the history says `credential-not-revoked`, and remember that some credentials, such as an AWS STS session, work until they expire whatever Vault does.

## v0.27.0

**New, nothing to change:** a `gcp-sm:` secret reference reads a secret from Google Cloud Secret Manager with `gcloud`, anywhere a `vault:` reference goes: `gcp-sm:prod-pgops#password` for a key of a JSON secret, `gcp-sm:prod-webhook` for the whole secret, `projects/P/secrets/S` for another project and `/versions/V` for another version. `secret.IsRef`, `secret.RequireRef` and the targets file accept it. A value that started with `gcp-sm:` was refused before, so no existing reference changes. ([Secrets in Google Cloud Secret Manager](guides/secrets.md#secrets-in-google-cloud-secret-manager))

## v0.26.0

**New, nothing to change:** an `aws-sm:` secret reference reads a secret from AWS Secrets Manager with the `aws` CLI, anywhere a `vault:` reference goes: `aws-sm:prod/pgops#password` for a key of a JSON secret, `aws-sm:prod/webhook` for the whole text, `?version-stage=` or `?version-id=` before the `#` for another version. `secret.IsRef`, `secret.RequireRef` and the targets file accept it. A value that started with `aws-sm:` was refused before, so no existing reference changes. ([Secrets in AWS Secrets Manager](guides/secrets.md#secrets-in-aws-secrets-manager))

## v0.25.0

**New, nothing to change:** `processtest.Tool.FastWaits()` makes a test of an action whose steps wait or retry (`Poll`/`Within`, `Attempts`/`Wait`) take milliseconds instead of the wait: the runs count the time instead of sleeping it, and show the same steps, result and audit lines. It is off unless you ask. ([Testing](guides/testing.md#testing-a-whole-action))

**Fixed:** `zoidberg new --from SCRIPT` read a line that defines a function and goes on (`f() { ...; }; export X=1; f`, `...; set -e; f`) as state only, so the call ran again in every step after it, and read `...; trap '...' EXIT` and `...; read x` as state, so the trap fired at the end of every step and the read waited in every one. The commands after a definition are now judged one at a time: state stays state, the first command that does something starts a step (made once, where the script has it), and `trap`, `read` and `exec` are refused as they are at the start of a line. A definition followed by `&` (`f() { ...; } & f`) is refused: bash makes it in the background, so `f` is not found. A value made by a command after a definition (`f() { ...; }; X=$(f)`, `export X=$(echo 1)`) is refused too, as it is at the start of a line: the command would run again in every step. Import the script again to get the new steps; a tool you have already made keeps working as it was.

**New, nothing to change:** `engine.WaitUntilDone(name, checks, check, limits)` makes a step that only waits, for a step of your own: no `Apply` to write that is never called, and the generated docs say "apply: none, the run waits for it". `limits` must have `Poll` and `Within`, or it panics when the tool is built. Steps that wait with `Limit` and `Poll` today work as before.

## v0.24.0

**Fixed:** a command the tool prints for you to paste (`runs confirm`, a plan's approve and apply, the hint for marking a step done) wrote an invisible or reordering character in a step or file name, such as a right-to-left override, as `\u202e` inside `$'...'`. macOS's own bash (3.2) doesn't read that, so the pasted command named a different step and failed. The character is now written as the bytes of its UTF-8 (`\xe2\x80\xae`), which bash 3.2, newer bash and zsh read back as the same name; the dash that ships with macOS (`/bin/dash`) reads no `$'...'` at all. Only a name with such a character is printed differently. The guide and the commands page now say a step can be marked done when it failed, needs a person's fix or was in progress when the run was killed.

**New, nothing to change:** `--resume --mark-done STEP --reason "..."` says the step a run stopped at was done by hand, and goes on from the next step without checking or applying it. The audit log gets a step line with the result `marked-done`, `marked_by` and `reason` (and `plan` for a plan's run); `runs show`, the change record and the target's webhook (`marked_done` on its messages) say who and why. A gate, a manual step, a parked run and a revert can't be marked. A revert and `--undo-on-failure` leave a marked step alone and say so. New in `engine`: `Options.MarkDone`, the result `MarkedDone`, `MarkDoneError` and `RunChanges.MarkedDone`. See [run history](guides/run-history.md#a-step-you-fixed-by-hand).

**Changed:** `mark-done` is now a flag every action takes, so a parameter can't be called `mark-done`: `New` panics for one. Rename the parameter before you upgrade. Nothing else changes.

**New, nothing to change:** the `end` message a target's webhook gets for a run that parked has two more fields, `parked_step` (the step it waits at) and `due` (when it can be resumed, RFC3339 in UTC), so a receiver matches a parked run without reading `text`. A failed run already had `failed_step`. `v` stays 1, and a message that doesn't apply leaves its fields out. See [targets](guides/targets.md#reasons-and-webhooks).

**New, nothing to change:** `shell.Step` has two fields that make its check able to say "couldn't tell": `NotDoneExit` (the exit codes of the check that mean "not done") and `DoneWhen` (reads what a check that exited 0 printed). With either set, any other non-zero exit, or a command killed by a signal, fails the step with the command's stderr before any apply runs, in a run, a dry run and a plan. A step that sets neither is unchanged: a non-zero exit is still "not done". See [cloud CLIs](guides/cloud-clis.md).

## v0.23.0

**New, nothing to change:** a target can set `min_build`, and a run by an older build, one with no version or one made with local changes is refused on it with the new exit code 13 (`old-build`). A target without it is unchanged. A script that treats an unknown exit code as a failure needs nothing; one that lists codes can add 13. See [keeping builds up to date](guides/teams.md#keeping-builds-up-to-date).

**Behaviour:** a `--resume` by another build than the one that started the run prints a warning, and the audit log's `start` line has `build` and, on that resume, `started_by_build`. Runs started before this release record no build, so their resume says nothing.

**New, nothing to change:** a tool can be built with a shared policy (`cli.SharedPolicy`, set in `main` next to `Version`), so that the guarding members of its targets come from an object in the team's bucket instead of each machine's targets file, and the new exit code 14 (`policy`) says the policy can't be read or doesn't allow the run. A tool that doesn't set it is unchanged. A script that lists exit codes can add 14. The audit log's `start` line gains `policy`. See [a policy engineers can't edit](guides/teams.md#a-policy-engineers-cant-edit).

**New, nothing to change:** a tool with a shared policy has `policy export` (prints the policy its targets file means) and `policy diff` (says where the file's guard differs, exit 0, 5 or 14), and `cli.PolicyLocation` has `Observe`, which reads the policy and only says where it differs. A policy object over 1 MiB is refused (exit 14), a policy that names an action the build doesn't have is skipped, and a run the policy refuses says 14 before an unreachable state store says 2. `policy` is now a command name a system can't use. See [moving to a shared policy](guides/teams.md#moving-to-a-shared-policy).

**New, nothing to change:** a shared policy can ask for `"identity": "sts"` (and name an `sts_endpoint`), and the tool then asks AWS who the credentials of the team's store are and records `identity`, `userid` and `account` on each `start` line and each answer. Nothing decides anything by them yet, and tools and policies without it are unchanged. A policy that asks and can't be answered for a run that changes something of a governed target gives 14. `policy identity` prints what a run would record. See [recording who ran it](guides/teams.md#recording-who-ran-it).

**New, nothing to change:** a shared policy with `"identity": "sts"` can also have `principals` (group names to patterns on the identifier AWS gives) and `pinned_roles`. Its `rules.run`, `rules.override_window`, `rules.confirm` and `rules.approve` (with `require_plan`) are then decided by who AWS says someone is, not by login names and the machine's groups; a policy without `principals` is unchanged. The answer to a handed-off step is kept under its writer's key in the team's s3 store (`answers/<userid>/<run id>/<step>/<ask>.json`), the run takes the writer from the key and accepts only an answer with its `ask`, and the awaiting line of such a run has `ask`, `identity`, `userid` and `account`. A plan is made and approved under the names of whoever did it (`plans/<digest>/made.json` and `approved.json` in the same store), and `apply` reads those, not the plan file; a plan made or approved before this release is made or approved again (exit 8). The s3 store reserves `answers` at the root of the prefix. The guide has the bucket policy the keys need, which we haven't tried on real AWS, and `policy identity --check` tries a write and a delete under another principal's key and expects both refused. With `--outside-window`, observe says where `override_window` would decide differently only while the window is closed. `rules explain` can't be given `--user` for such a target. See [deciding by who AWS says it is](guides/teams.md#deciding-by-who-aws-says-it-is).

## v0.22.0

**Breaking, no deprecation:** the module path is now `github.com/PMGCorp/zoidberg`; it was `github.com/TheLoomLabs/zoidberg`. The project moved to a new account, and a Go module's path is its address, so every tool that imports zoidberg must change its imports to move to this release. Nothing else changes: the code, the files and the command line are the same. This is decided by the maintainer and is not preceded by a deprecation, because the address itself changed.

To move a tool, in its module (the folder with its `go.mod`):

```sh
go mod edit -droprequire github.com/TheLoomLabs/zoidberg
grep -rl --include='*.go' --include=.goreleaser.yaml 'github.com/TheLoomLabs/zoidberg' . |
  xargs perl -pi -e 's#github.com/TheLoomLabs/zoidberg#github.com/PMGCorp/zoidberg#g'
go get github.com/PMGCorp/zoidberg@latest
gofmt -w .
go mod tidy
go run . docs > DOCS.md   # if the tool keeps generated docs
go test ./...
```

`perl` does the rewrite the same way on macOS and Linux (`sed -i` differs between them); `gofmt -w .` puts the imports back in order. The `.goreleaser.yaml` that `zoidberg init` writes sets the tool's version through the old path too, so it is rewritten with the imports. A tool that has a `replace` line for zoidberg, or a copy of the old path in a workflow file or a script of its own, changes those by hand: `grep -rn TheLoomLabs .` finds what is left.

Releases up to v0.21.1 stay where they are: they can still be installed and imported at the old path (`go install github.com/TheLoomLabs/zoidberg/cmd/zoidberg@v0.21.0`), and a tool that has not moved keeps building against them. v0.21.1 only adds a `Deprecated:` line to the old module's `go.mod`, so that `go get` and `go list -m -u` say where it went. It is tagged in the repository at its new home, so a release built from it is signed there: check it with `--repo PMGCorp/zoidberg`.

To check the download or the attestation of v0.21.0 or an earlier release, name the old account: `gh attestation verify <file> --owner TheLoomLabs --signer-workflow TheLoomLabs/zoidberg/.github/workflows/release.yml`. `--repo TheLoomLabs/zoidberg` does not work for them: GitHub now takes that name to be the moved repository.

Releases from v0.22.0 are at `PMGCorp/zoidberg`, as [Install](install.md) says. `zoidberg init` writes the new path. `zoidberg skill install` still works the same, and in a tool that has not moved yet it says so, because the skill it installs writes imports at the new path.

**Changed:** [Stability](stability.md) says what zoidberg promises not to break before 1.0: the Go API of thirteen packages, the files and output a tool writes, and that a run an older release started resumes. `store` and `s3store` are experimental. A new CI job, `api-compat`, fails a change that breaks a stable package's API without the notice the page describes; a removal that the maintainer decided on is said here, on a line that starts `**Breaking:**` (or `**Breaking, no deprecation:**`) and names the symbol. Nothing breaks: no behaviour changed. The README no longer says the Go API can change between releases: before this release it had not changed incompatibly since v0.10.0.

**Changed:** zoidberg and the tools `zoidberg init` makes now ask for Go 1.27.0, not 1.27.4: the `go` line is the minor release, with no patch pin, so a team on an earlier 1.27 patch no longer has to upgrade Go to build. Nothing breaks: a tool with `go 1.27.4` still builds. Tools that were made earlier keep their own `go` line; lower it to `go 1.27.0` by hand if you want (zoidberg itself no longer needs more). The policy is in [Go versions](install.md#go-versions): zoidberg supports the two newest Go minor releases, and when a new one comes out the oldest is dropped in the next minor release, said here. Today the floor is Go 1.27 because zoidberg uses `encoding/json/v2` and the standard `uuid` package: Go 1.26 has `encoding/json/v2` only behind an experiment and has no `uuid` package. A dependency update that raises the `go` line above the floor now fails the unit tests (`TestGoVersionMatchesGoMod`), with a message that says what to do.

**Changed:** a step is checked again after its apply returns, and is `applied` only if the check now says done. If it still says not done, the step fails with `applied, but its check still says not done` (`phase` `verify`), and `--resume` runs it again from its check; a check that returns an error after the apply fails the step with `applied, but checking it again failed: <the error>`. Nothing new is written to the audit log or the JSON events. What an existing tool may see:
- A step whose `Check` always returns false and does not say so now fails after it applies. Say it has no check by returning the `no-check` finding from a `Lint` method, or opt out with `engine.Limit(step, engine.Limits{NoVerify: true})` (`Limit` replaces a step's other limits, so restate them). A type of yours that embeds a ready-made step with no check is invisible to the linters, so it needs the same.
- A script step whose check always exits 1 now fails after it applies; give it a check that can say done, or `NoVerify`.
- A check that is slow, takes a lock or writes something now does so once more per applied step; `NoVerify` turns it off. A provider slow to show a change: set `Attempts` and `Wait` (the later attempts only check) or add a step that waits with `Poll` and `Within`.
- The outputs the check sets after the apply replace the apply's under the same key, and an HTTP step whose check no longer returns a `CheckOutputs` part fails.
- `--undo-on-failure` does not undo a step that failed this way.
- Tests: a fake must show the change after the apply. `sqlstep.Fake` (and `sqlexec`, `mssqlexec`, `mysqlexec`) with no `Func` answers that check "done", so a test that counts its calls sees 3 where it saw 2 (`Call.Rechecking` is true on the third; `engine.Rechecking(ctx)` tells a fake of yours the same). The shell, ssh and http fakes with no `Func` already say a check is done, so nothing changes for them; one with a `Func` that never changes its answer now fails.
- In the gallery's `pgfailover`, a wrong `--app-name` used to leave the restart step `applied`; it now fails, as any step does whose check can't see the change.

([A check is the proof](guides/writing-actions.md#a-check-is-the-proof), [Testing](guides/testing.md))

**New:** a run says how long each step took last time and about how long is left, from the audit log: a line before the first step says which run the numbers are from, a step's line has `(1m40s, last time 1m12s)`, and `about 4m left` follows each step. A dry run says how long the last run took. With `--output json` they are fields of the `start` and `step` events (`last_run_at`, `last_values`, `last_took`, `last_questions`, `took`, `last`, `left`, `left_not_counting`); `rehearse` has `took` and `last_took`. Nothing is shown for an action with no earlier run, and nothing is written that wasn't: logs from before work. ([Run history](guides/run-history.md#how-long-a-step-took-last-time))

**Fixed:** a log that a crash left in the middle of a line no longer loses the next record. The first record a run wrote after the crash was glued
onto the half line, so the run lost its start line (its user, ticket and reason) and the log held a damaged line from then on; it now starts on a line of its own. Logs already glued stay
damaged: `runs export` exits 1 for them, as for any damaged line, until the line is repaired or removed.

**Fixed:** `runs export` exits 1 for a damaged line, since v0.21.0, and that included the half-written line a crash leaves, so every export that read the log failed until someone edited it. A
half-written line (the front of a record, cut short, with or without the zero bytes a power loss leaves after it) is now skipped with a warning that names the file and the line, in `runs export` and in the
commands that list runs, and the export exits 0 when nothing else is wrong. A whole record in front of such zero bytes is read as the record. Any other line that isn't a record still makes the export exit 1.

## v0.21.0

From v0.20.0.

**New:** `--change ID` records the change ticket a run is made under, apart from `--reason`, on the start line of the audit log, in the JSON start event, in `runs --output json` (`change`, and `changes` for a run resumed under another ticket), in `runs show` and its Markdown change record, and in the target's webhook message (a `change` field, and "(change ID)" in its text). `runs --change ID` lists the runs made under a ticket, by any of their invocations. Two target fields use it: `require_change` refuses a run without it, and `change_pattern` is a regular expression the whole ID must match. `apply` uses the plan's ticket and refuses a different `--change`; `runs resume-due` takes `--change` as it takes `--reason`. Nothing changes until a target uses the fields or a run is given the flag.

**New:** a target's `standard` lists the actions, by their whole command path, that run without an approved plan on a target with `require_plan`: standard changes. Everything else a run is held to still applies, and the run is recorded as standard (`standard` on the audit log's start line and the JSON start event, in `runs --output json`, `runs show`, the change record and the webhook). A path that names no action is refused when the file is read. An older tool refuses a targets file that holds `standard`. Nothing changes until a target lists an action. ([Standard changes](guides/safe-production-changes.md#standard-changes))

**New:** `runs export --since TIME` writes one row for every run in a period, as CSV (a header row, RFC 4180, times in UTC) or JSON, for an audit: who ran it (every person who started or resumed it), the tickets, the plan and its approver, who confirmed a step, standard, outside-window, recovery and fleet. A run is in the period when any record of it is. A text cell that begins with `=`, `+`, `-` or `@` has a `'` in front, so that a spreadsheet doesn't run it. `runs --output json` has `confirmed_by`. A log that can't be read in full (a permission, a line that isn't a record) is named on stderr and makes the command exit with code 1, the rows that could be read still written. ([Exporting runs for an audit](guides/run-history.md#exporting-runs-for-an-audit))

**Fixed:** a filter on `runs` (`--change`, `--result`, `--fleet`) judged only the part of a run that came after another person's line split it (a refusal takes no lock, so it can be written between a run's lines), and could hide the run: `runs --change CHG-1` found nothing for a run listed with `[CHG-1]`. It now judges the whole run. `runs report` read the same lines and counted the confirmations on them the same way, so its counts for a period could be short too; they are right now.

**New:** a target's `recovery_time` gives how long an action should take, by its whole command path (`{"db restore run": "30m"}`). A run of a listed action is recorded with it on its audit start line, and `runs`, `runs show`, `runs --output json` (`recovery_time`, `elapsed_seconds`, `recovery`) and the change record show the time from its first start to its final end and, for a run that ended ok, whether it was within or over. The result stays `ok`. A path that names no action is refused when the file is read, and an older tool refuses a targets file that holds `recovery_time`. Nothing changes until a target lists an action. ([Measuring a recovery](guides/run-history.md#measuring-a-recovery))

**Changed:** `change` is now a flag every action takes, so a parameter can't be called `change`: `New` panics for one, and `new --from` names the parameter of a `$CHANGE` variable `--change-name`. Rename the parameter before you upgrade.

**Changed:** a targets file that holds `require_change` or `change_pattern`, and a plan file that holds `change`, is refused by a tool built with an earlier version ("unknown field"). Update the tool first.

## v0.20.0

From v0.19.0.

**Changed:** `mysqlexec` uses version 1.11.0 of the MySQL driver, which needs MySQL 8.0 or later, or MariaDB 10.11 or later: a tool
whose SQL steps talk to MySQL 5.7 or an older MariaDB can no longer connect to it. Keep the tool on v0.19.0 until the server is upgraded.

**Changed:** every `--output json` writes a character that prints as nothing or reorders the text around it (the zero-width and bidirectional controls such as `\u200b` and `\u202e`, the other Unicode format characters, the line and paragraph separators, DEL and the C1 controls) as a `\uXXXX` escape, as the text output shows them; before, they were written as they are, so a CI job or a chat bot that printed the line could show a step name or an error that read differently from what it was. A reader that decodes the line gets the same text; one that compares the raw line to a string with such a character in it sees the escape. The zero-width joiner and non-joiner stay. A decoded field is still the exact text: escape it before showing it to a person. ([JSON events](reference/json-events.md))

**Changed:** a target's webhook message shows a character that prints as nothing or reorders the text around it (a zero-width space, a right-to-left override), and a control character, as an escape such as `\u202e` in the fields a person reads in a chat: `text`, `reason`, `user`, `failed_step`, `step`, `who` and `command`. The chat decodes the JSON, so before, a step name or a value with such a character read differently there than it was. `values` and the other fields stay exact. ([A target's webhook](guides/targets.md#reasons-and-webhooks))

**Changed:** a parameter's `Usage`, `Default` and `Choices`, and an example's `Text`, show an invisible or bidirectional character (and a control character) as an escape such as `\u202e` in the action's `--help` and in `docs`, as the descriptions and the steps' text already did; before, they reached the terminal or the rendered page as they are. A `DOCS.md` whose parameters held such a character needs regenerating: `go run . docs > DOCS.md`.

## v0.19.0

From v0.18.0.

**Changed:** a secret a server or a command echoes back is taken out of the output and the errors in more forms than before: in lower or upper case, as ASCII-only JSON (each non-ASCII character as a `\uXXXX` escape), as Go writes JSON (`&`, `<` and `>` as `\u0026`, `\u003c`, `\u003e`), in either
case of hex, and percent-encoded with lower-case hex. It applies wherever a tool redacts a secret it resolved (script steps, steps with `Secrets`, credentials) and to the query values an HTTP error hides. Text that equals the
secret in another case is shown as `[redacted]` too, so a short secret takes a word of the same letters with it.

**Fixed:** when a command's output reaches the 1 MiB limit in the middle of a secret, the longest start of any of the tool's secrets at the cut is taken out; before, the start of the first secret in the list that matched was, and a longer start of another could stay.

**Changed:** a step name in a target's `rules.confirm` that matches no step is refused, before any step, for an action that takes parameters as well as for one with fixed steps; before, an action built from parameters was never judged, so a typo dropped the two-person rule without a word. A name counts as a step of an action when the run has it, or when the action builds it with the values `lint` uses, with each yes/no parameter on, or with each of a parameter's other `Choices`. A step that only a free-text value makes (named from a `--host`, say) can no longer be named in a rule: give the parameter `Choices`, or name a step the action has with its default values. `check` and `rules explain` say the same, with the nearest name. Where an action can't be built for those values, the run goes on with a warning. ([A step another person confirms](guides/second-person.md))

**Changed:** the check that refuses a password in a target's `settings` also refuses `passphrase=`, `api-key=` (`api_key=`, `apikey=` too), `authorization=`, and a header written `Authorization: Bearer ...` or `X-Api-Key: ...`. A setting that held one now fails with the error on the file; move the value to `secrets`, as a reference.

**Changed:** `zoidberg init` prints a note when the first element of the module path has no dot (the default, the tool's name, has none; `acme/ops` has none either): another module can't import such a path and `go install` can't fetch it, so the note says to run `go mod edit -module github.com/you/<tool>` in the tool's folder if the tool will be shared that way (or to give `--module github.com/you/<tool>` to `init`). Nothing else about init changes.

**Fixed:** `new --from` a zsh or ksh script no longer makes parameters of the variables its shell sets (`ZSH_VERSION`, `KSH_VERSION`, `BASHPID`; and, in a script of the shell that sets them, `ERRNO`, `HISTCMD`, and in a zsh script `HOST`, `GID`, `path`, `status`...) or of an array (`${m[a]}`, `m[a]=1`, `typeset -A m`): a step used to get `KSH_VERSION=""` and the script took another branch. An element assignment is state for the steps after it. A `#!` line naming `ksh93`, `mksh` or `pdksh` is accepted as a shell, and the steps run in it; it was refused as "not a shell". `function name { ...; }` is accepted wherever a command may start (one line or several, after `;`, `then` or `&&`, inside another function, with a comment after the name); before it was refused with "a closing fi, done, esac or } with nothing open". A function defined inside another command (`true && function f { ...; }`, in an `if` or a loop) is refused with its line and "put the definition on a line of its own", since the steps after it could not call it; before, the same message was a confusing one about a closing `}`. A one-line group written without the `;` before its `}` is refused with the line and how to write it. ([Starting from a shell script](guides/from-a-script.md))

## v0.18.0

From v0.17.0.

**Changed:** `lint` on a tool with no actions yet says "no actions yet" and exits 0 (it was a usage error, exit 2), so the CI step a new tool has is not red before its first action is written.
**Changed:** `--confirm-wait` (on an action and on `apply`) takes a length of time written as every other flag and field of the targets file does: `30d` and `2w` as well as `15m` or `36h`
([lengths of time](reference/commands.md#lengths-of-time)). What it took before it takes the same way. `lint` has a new rule, `stub-step`: an action that still has the `todo` step `zoidberg new` writes is
a finding, so the `lint` step of a tool's CI, which `zoidberg release-setup` writes, fails until the stub is replaced; silence it with a `LintIgnore` for the step if an action is meant to stay a stub. A shell step that
was written by hand with `From` set is told in the `no-check` finding that its field is `CheckArgv`. `release-setup --private` says "to a job that had none" when only a job added later got the step, and a step moved by hand to
after `setup-go` is not given a second one.

**Changed:** `zoidberg new --from` a script: `XDG_*`, `LC_*` and `SUDO_*` names, and the names ssh and its agent set (`SSH_AUTH_SOCK`, `SSH_CONNECTION`...), are never parameters; a
runbook's own `SSH_HOST` or `SSH_USER` still is. A credential-looking name that gives itself a default (`TOKEN=${TOKEN:-x}`) is named in the short output with the other credentials.
A script that has `set +e` gets the line that a failing command stops the action, which the script may not do. A warning wraps at 90 characters in the short output; `--notes` has it whole.
When `--resume` finds only a run with other values, the command it prints to go on with that run gives the values that changed and the ones you typed as a flag; a value the
environment gives again is left out of the command and named after it (`with the environment as it is now: --pw from $PW_VAR`). The command is shorter; the values of a run are
still printed where they were (`runs show`, the line that starts a run), so keep secrets out of them.

**Changed:** `zoidberg record` with input that is not a terminal no longer shows bash's two lines about job control, and the bash that macOS ships no longer prints its notice about zsh. A system or a resource that has no
description is listed in `--help` as `Commands for <name>`, not with a blank; a description you write still wins.

**Added:** `zoidberg new --from script.sh --secret NAME` (repeat it) makes a variable of the script a parameter that takes a secret reference, never the secret: its default is `env:NAME`, a
value that is not a reference is refused without being shown, the step gets the variable resolved at each run, and the run's header, `runs`, the audit log and the run's state hold only the reference.
`secret.RequireRef` is a `Validate` for a parameter of your own that takes a reference, and `shell.Step` has `Secrets` and `Resolver` fields. Nothing changes for a tool already made: no parameter takes
a reference until you say so. Runs recorded before keep what they hold: to find a secret one took as a parameter, `runs show` the action and read the parameter; delete that run's folder under the state directory.

## v0.17.0

From v0.16.0.

**Changed:** `zoidberg new --from` a script and `zoidberg record` print a few short lines after "created ..." (the parameters, that their values are recorded, a
credential-looking name kept out, a manual step, the warnings, and that the steps have no checks yet) instead of every note. `--notes` prints them all, as before, so
anything that read the notes from the output of `new` or `record` should pass it. An action made from a script that has parameters now carries the note that a
parameter's value is recorded, and what keeps a secret out of the record, in the comment at the top of its file; a tool made before keeps the file it has.

## v0.16.0

From v0.15.0.

**Changed:** an action that `zoidberg new --from` or `zoidberg record` makes from a script now has each step as a literal,
`<action>Step{Name, Does, Run, Check, Above, From}.Step(values)`, with an empty `Check` under the command: fill it in with a shell command that exits 0 when the step's
work is done, and it can use the script's variables ([Writing a check](guides/from-a-script.md#writing-a-check)). The step is named after the comment above it when there is one,
the script's header comment is the action's description even when a line such as `set -euo pipefail` follows it, and `NAME=1` in an echoed message or a here-document no longer
stops `$NAME` from being a parameter. A script variable named like a flag every action takes (`$TARGET`, `$REASON`...) is the parameter `--target-name` (a tool made from
such a script used to panic at start), a here-string (`cmd <<< "$X"`) is no longer refused as a here-document that is never closed, and a recording's
failure names the step's place in the action (`recorded step 2`), not a line of the recording's own script. An apostrophe in a comment of a script
(`# don't wait`) no longer hides the variables after it from the import, and a variable named only in a comment is not a parameter. `lint` tells a step made from a script to fill in its
`Check` (it said `CheckArgv`), and a command ended by a signal reads `ended by a signal (killed)`, not `killed by signal killed`. A file made before keeps working as it is. A failing step says what the command said, then where it is from
(`load balancer not reachable (deploy.sh line 21, exit status 1)`), not the generated shell: `shell.Step` has a new field, `From`, which does that for any step
that sets it, and a step without one reads as before.

**Changed:** a setting a script gives a default from itself (`ENV="${ENV:-staging}"`, `ENV=${ENV:-staging}`, `export ENV=${ENV:-staging}`, `: "${ENV:=staging}"`; the colon forms with a plain default) is now a parameter, `--env`, with that
default: it was not one, and `--env prod` was an unknown flag. A parameter of an action made from a script takes the environment variable of the script's name when its flag is left out, then its default, and the value is
settled before the run starts, so the header, `runs`, the audit log and the run's own state hold the value the steps get. Before, a value from the environment reached a step without being recorded: `LB_READY=1 tool ...` ran
with `lb-ready=""` in the record. `cli.Param` has a new field, `Env`, which does that for a tool you write: the flag, then the variable, then `Default`. **A tool made before keeps its old generated shell, so it still records
what its parameters were given and not what its steps saw when the environment supplied the value.** To bring one up to date, make the action again with `zoidberg new ... --from` into another folder and copy your checks over, or add
`Env: "NAME"` to each `cli.Param` of the action and change its `...Params` line to `if [ -n "$1" ]; then export NAME="$1"; else unset NAME; fi; shift` for each. A `--resume` that finds no run with these values, because a value now comes from
the environment or a flag, says which value changed (and from which variable) and gives two ways on: a new run, in which a step with no check runs again, or the old run as it was.
Since a parameter now takes the environment's value, the names that never become parameters are more: more names that look like credentials (`PW`, `PSWD`, `JWT`, `BEARER`, `SIGNING_KEY`...) and the variables a machine or terminal commonly exports
(`NAME`, `LOGNAME`, `HOSTNAME`, `USERNAME`, `SHLVL`, `XDG_*`, `SSH_*`...): a script that reads `$NAME` as its own setting now gets no `--name`, so give the setting a name the machine doesn't have.

**Changed:** a `--resume` that is missing a value says where to see the run's values (`<tool> runs --action "..."`); `zoidberg new` refuses a reserved system or resource name with
a name to use instead, and [the reserved names are listed](reference/commands.md#names-a-tool-cant-use); `lint` and the notes of an import read right for one finding or one credential.

**New:** a run can wait hours or days without a terminal held open. `engine.WaitFor`, `engine.WaitUntil` and
`engine.Limits{Park: true}` (with `Poll` and `Within`) end the run's process at the wait: the run records when it is due and
exits with the new code 12, `parked`, and a later `--resume`, by anyone, goes on once it is due, or says so and exits 12 again
([Parking a run](guides/timeouts-and-retries.md#parking-a-run-for-hours-or-days)). `--abandon` ends a parked run. `runs`
shows parked runs with when they are due, and `rot` lists one nobody resumed (`parked-overdue`). A new run over a parked one
is refused with exit 4, and a parked `apply` resumes after its plan's expiry. A tool that doesn't use these steps behaves as before.

**New:** `runs due` lists the parked runs, and `runs resume-due` goes on with every one that is due, so one cron or CI line replaces a line for each parked
run ([One cron line for every parked run](guides/timeouts-and-retries.md#one-cron-line-for-every-parked-run)). `engine.Options.ResumeParked` makes a resume fail,
writing nothing, when the run is no longer parked. Nothing in an existing tool changes.

**New:** the `state` of a parked run has a `parked` record, and the audit log's `parked` result, `due` and `note` fields are
added: a program that reads them should ignore what it doesn't know, as it does for other fields.
`engine.Options.Clock` is new, for tests that move time.

## v0.15.0

From v0.14.0.

**New:** `zoidberg new <system> <resource> <action> --from script.sh` makes an action from a shell script, with a step for each command,
the variables it reads as parameters, and no checks yet, so `lint` lists the steps ([Starting from a script](guides/from-a-script.md)).
`--from` chooses by the file: `.sh`, `.bash`, or a `#!` line naming a shell is a script, and everything else is read as a runbook, as before.
`zoidberg record <system> <resource> <action>` does the same from a shell session: it starts your shell (bash or zsh), and when you type `exit` makes the
action from the commands you ran, with secrets on a command line replaced by variables and an interactive session (an editor, a database prompt) as a manual step
([Recording a session](guides/recording-a-session.md)). A saved list of commands works with `--from`, as a script does.
Nothing in an existing tool changes.

**New:** a target's `rules` can hand a manual step or gate to another person with `rules.confirm`: the run says who must confirm and
how, waits up to `--confirm-wait` (15 minutes; `apply` has the flag too), then stops with exit code 3 and `--resume` goes on. The other
person confirms with `<tool> runs confirm RUN STEP` (or `runs decline RUN STEP --reason ...`) from their own terminal, against a store
they share with the run ([A step another person confirms](guides/second-person.md)). The audit log has the new result `awaiting`
and the new fields `who`, `via` and `confirmed_by`, and the JSON `ask` event has `handed_off`, `who` and `command`; a program that reads
either should ignore what it doesn't know. A target's webhook gets an `awaiting` message. A target without `rules.confirm`
behaves as before. `runs` and `runs show` now keep a run whole when another person's line, such as a refused attempt, was written between
its lines; before, such a run showed only its newest lines. The line of `runs confirm` has the new field `groups`: the groups of the rule the confirmer was in on their machine, which the run accepts for a group rule.
A `rules.confirm` rule that names a step that none of the actions it names has refuses the run of such an action (exit 2), and `check` reports it, since such a rule would hand nothing off.
Every action's `--help` lists `--confirm-wait`, so the flag column of the output is a little wider, and a tool's `DOCS.md` has a row for it: regenerate it with `go run . docs > DOCS.md`.

**New:** a `vault-lease:` reference, such as `vault-lease:database/creds/app#password`, asks Vault for a credential made for the run (the
database engine, or any engine that returns a lease), and the run revokes it when it ends, whatever the outcome; a tool that dies first
leaves it to its TTL and the next run of the action with the same values revokes it ([Credentials made for a run](guides/secrets.md#credentials-made-for-a-run)).
Nothing changes for a tool that doesn't use one. For one that does: the audit log has the results `credential-made`, `credential-revoked`,
`credential-not-revoked` and `credential-expired` and the fields `lease`, `path` and `expires` (never a value), and `dry_run` on the `start`
line of a dry run, `check` or `plan` that made a credential, whose `end` line has the result `dry-run`; a program that reads the log should
ignore what it doesn't know, and `rot` already does. `--output json` has a `credential` event with `lease`, `path` and `expires`.
`runs show` and the change record list the credentials, and `state.json` has `credentials`, the live credentials of the action by ID. In Go,
`engine.Options` has `RevokeCredential`, which `cli` sets, and a new package `internal/cred` holds the credentials of a run.
The token that runs the tool needs `update` on `sys/leases/revoke/<path>/*` as well as access to the credentials; the tool says so before
a step uses a credential it can't revoke.

**New:** `<tool> rules explain [system [resource [action]]]` says what a target's rules and settings say about running an action, before anyone
tries: who may run it, whether you (or `--user`) may, the window, a plan or a reason needed, who approves a plan, and the steps `rules.confirm` hands to
someone else, in the words of the refusals ([Asking before you try](guides/teams.md#asking-before-you-try)). It changes nothing; the exit code is 0
unless `--exit-code` is given. `rules` is now a reserved command name, so a tool with a system called `rules` panics at registration: rename the system.
A run's refusals are unchanged except one: when the maintenance window is closed and `rules.override_window` doesn't allow you, the refusal names who may run outside it instead of suggesting `--outside-window` to you. What keeps a run from starting is now decided by one function, which the explanation shares.

## v0.14.0

From v0.13.0.

**New:** `<tool> rehearse` runs, unattended, the actions that set the new `Action.Rehearse` field against a target that isn't
production, and says which broke ([Rehearsing on staging](guides/ci-cron-and-bots.md#rehearsing-on-staging)). Nothing changes unless
you set the field on an action and run the command: it refuses a production target, and needs one target marked `"production": true`.
Its runs are ordinary runs with the reason `rehearsal`. The exit codes are the existing 0, 1, 2 and 6.

**New:** `<tool> rot` says which processes may have rotted: never run, not run successfully in a while, last run failed or
was stopped, run only on staging, or changed since the last successful run ([Run history](guides/run-history.md#which-processes-may-have-rotted)).
Nothing changes unless you run it. A target in the targets file can say `"production": true`, which only `rot` reads. (An earlier version refuses a targets file with that key, so remove it before going back.) `rot --exit-code` exits
with the new code 11. The audit lines `runs` reads gain `scope` and `scope_path` fields, and `engine.Fingerprint` is exported
so a program can compare a process with what a run recorded.

**New:** an action can use another action: `cli.Use` and `Action.Uses` put the used action's steps in the list of the one that
uses it, as one run, so its dry run, gates, resume, revert, plan, rules and lock cover them ([Composing
processes](guides/composing-processes.md)). The events and the audit log gain `scope`, `scope_path` and, on the first line of a
use, `scope_params`; they are on the lines of steps of a used action only. Nothing in a tool that uses no other action changes, and its
runs resume as before: the fingerprint of an action with no use is what it was. Registration panics on a cycle of uses, and `lint`
has a new rule, `uses`.

**New:** `zoidberg skill install` puts the zoidberg skill where your coding assistants look, in one command: your home
folder's skills folders, or with `--project` the current folder's. Run it again after upgrading to bring the skill up to
date; it never touches a `zoidberg` folder it did not make ([Install](install.md#the-skill-for-claude-code-and-codex)). Nothing in a tool changes. `zoidberg init` mentions it
in its next steps.

**Changes:** `<tool> docs` now draws each action as a diagram: a [Mermaid](https://mermaid.js.org/) flowchart of its
steps under the action's heading, and one legend per page ([Documenting an action](guides/documenting-actions.md#the-diagram)).
GitHub shows it with nothing to install. A tool's committed `DOCS.md` no longer matches the code after the upgrade, so
`docs --check` fails: the `TestDocs` that `zoidberg init` writes fails in `go test ./...` until you regenerate the file
once, with `go run . docs > DOCS.md`. The failure message names the first line that differs, which is the new legend or a diagram. Nothing else changes: no command,
flag or exit code, and no state or audit file.

## v0.13.0

From v0.12.0.

**New:** `<tool> lint` reads every action of a tool and says what is wrong with how it is written, before any
run: a step with no check, a check that is the apply, an HTTP check that isn't `GET` or `HEAD`, a duplicate
step name, an action with no steps, a gate that asks before nothing. A finding is a fact about the code, and
one that is intended is silenced in the action's code with a reason (`cli.LintIgnore`). Exit code 1 when it
found something ([Linting a tool](guides/linting.md)). `zoidberg init` puts `go run . lint` in a new tool's CI
workflow; a tool made earlier adds the step by hand, after `go vet ./...` in `.github/workflows/ci.yml`. A step
of your own can say what is wrong with itself with a `Lint` method (`engine.Linter`). A tool that has a system
named `lint` must rename it: the command is reserved, as `check` and `docs` are.

## v0.12.0

From v0.11.0.

**New:** `plan_expires_after` and an inventory's `timeout` in the targets file, and `runs clean --older-than`,
take days and weeks (`30d`, `2w`) as well as hours and minutes, as `runs report --since` does
([lengths of time](reference/commands.md#lengths-of-time)). `zoidberg release-setup --private` now works on a
tool that exists: it adds the step that gives git a token for the private modules to `ci.yml` and `release.yml`
in place, or replaces zoidberg's own step there, and changes nothing else ([If a shared module is
private](organising-work.md#if-a-shared-module-is-private)). The modules you give are all of them, so a shorter
list removes one.

**Changed:** a window's `zone` written as `Europe//Berlin`, `./Europe/Berlin` or `Europe/./Berlin` is refused,
as `Europe/Berlin` is the name.

**Releases** are now made as drafts and published after their files are attested: each
archive, `checksums.txt` and the new `<archive>.sbom.json` (an SPDX list of the modules in the binary)
has build provenance that `gh attestation verify` checks. [Install](install.md) shows how. A release is
immutable once published (the repository's setting is on): from v0.11.1 on, its files and tag can't be
changed afterwards.

## v0.11.0

From v0.10.0.

**Changed:** the workflows `zoidberg init` and `zoidberg release-setup` write no longer have the step
"Access to the private zoidberg module", and nothing uses the secret `ZOIDBERG_READ_TOKEN`: zoidberg is
a public repository. A tool made earlier keeps working with its old workflows while the token is valid
(when it expires, CI fails at `go vet`). To update one, first delete the step "Access to the private
zoidberg module" from `.github/workflows/ci.yml` and `.github/workflows/release.yml`, then the secret
`ZOIDBERG_READ_TOKEN` from the repository's settings.

**New:** `--private` on `init` and `release-setup` for a tool that imports private modules of its own,
such as `zoidberg init ops --private github.com/acme-consulting/steps`. Each workflow gets one step,
"Access to private modules", that gives git a read-only token for them and adds them to `GOPRIVATE`.
The token is the repository secret `PRIVATE_MODULES_TOKEN`. For a tool that exists, add that step by hand to both workflows:
[If a shared module is private](organising-work.md#if-a-shared-module-is-private) shows it. (`release-setup`
writes it only into a `release.yml` it creates, and it creates none where one exists.) A step you wrote
yourself keeps working.

## v0.10.0

From v0.9.0.

**New:** `--targets` and `--concurrency` on every action run it on many targets with one command, such as
`--targets 'web-*' --concurrency 4`: each target's run is the run `--target` makes (its own lock, state, history, rules,
window, plan requirement and confirmation), a failing or refused target doesn't stop the others, and a summary says how each
ended. A new exit code, 10, says the targets that didn't succeed ended in different ways; when they ended the same way the
command exits with that code. The start event and audit start line of such a run have a new `fleet` field (the same on every
target's run; `runs show` and `runs --output json` give it), and with `--output json` every event has `target`, each target
ends with its own `end` event, and a `fleet` event comes before the command's `end` event: a script that reads the last `end`
event is unchanged. A step shared by every target's run must be safe to run at once; an action built with `Build` gets new
steps for each target. See [Running on many targets](guides/fleets-and-inventories.md#running-on-many-targets).

**New:** a fleet run can be made safe and finished. `--canary N|a,b` runs some targets first and the rest only if all of them
succeeded; `--max-failures N|N%` stops starting targets once more than N have failed (a percentage rounds down; a target
refused by its rules doesn't count, a canary that is refused stops the fleet); a state store that doesn't answer stops a
fleet from starting more targets; `--resume --fleet ID` with the same `--targets` finishes a fleet that stopped or partly
failed (failed and interrupted targets resume their runs, targets that never started start, targets that succeeded are left
alone); and `runs --fleet ID` lists a fleet's runs. The summary ends with the fleet's ID, a stopped fleet says why in its
summary and in the `fleet` event (`stopped`, and a `note` on a result), and a refusal line in the history carries the fleet ID, and the start and refusal lines of a fleet's runs carry `fleet_targets`, the names the fleet selected, which a resume checks (`engine.Options` has `FleetTargets`).
Exit codes are the rule they were: a fleet stopped by a rule never exits 0. Package `store` has `ErrNotAnswering`, which a
store of another kind wraps (`%w`) when it didn't answer its first request in time, to stop a fleet that shares it. See
[Running on many targets](guides/fleets-and-inventories.md#running-on-many-targets).

**New:** the targets file can name **inventories**, commands whose JSON output lists targets (`{"targets": {"web-1": {"settings":
{...}}}}`), so a fleet of forty hosts need not be written out: `"inventories": {"hosts": {"command": ["./hosts.sh"], "output_settings":
["host"], "defaults": {...}}}`. `output_settings` (required, `[]` for names only) lists the settings the output may set; any other key is refused. The command runs, in the file's directory, only when a run needs a target the file doesn't have, once per command, with
no cache; its output is checked (size, names, parameters, references only) and can set only `settings`: `rules`, `confirm`,
`require_reason`, `require_plan`, `windows`, `webhook` and `secrets` come from the inventory's `defaults` in the file (a secret
reference there may hold `{target}`). A name in the file and in an inventory is an error. `config show` lists the inventory's targets
and where each came from, and a fleet resume says when the inventory changed and refuses a target whose values changed since its run.
`shell.Exec` has a `Dir` field. See [Targets from an inventory](guides/fleets-and-inventories.md#targets-from-an-inventory).

**Needs:** `targets`, `concurrency`, `canary`, `max-failures` and `fleet` are flags of every action now, so an action with a
parameter of one of those names is refused when the tool starts: rename the parameter.

**New:** the state, locks and run history of a tool can live in an S3 bucket shared by a team (AWS S3, MinIO, Cloudflare
R2). A tool turns it on by importing `github.com/PMGCorp/zoidberg/s3store` in its main package (only then does it
download the AWS SDK) and the targets file names the bucket in a new `state` section: `{"state": {"s3": {"bucket": "...",
"prefix": "...", "region": "...", "endpoint": "...", "path_style": true}}}`. Credentials come from the AWS SDK's chain, not
the file. Without `state`, or with `--state-dir`, nothing changes. The lock is a lease that its holder renews and stops
holding after a minute without a renewal; another run takes it over after two and a half minutes by the bucket's clock.
Package `store` has `Register`, `Open` and `Unlocker` for a store of another kind. Saved step outputs are stored in the
bucket, so it must be private and encrypted; see
[Sharing state between machines](guides/teams.md#sharing-state-between-machines).

**New:** `--unlock` on every action breaks the lock held on that action and target (needs `--reason`, covered by the target's
`rules` like a run, recorded in the history as a run with the result `unlocked`), for a store with leases. A local state
directory has no lock to break and says so.

**Needs:** `--unlock` is a flag of every action now, so an action with a parameter called `unlock` is refused when the tool
starts: rename the parameter. A targets file that isn't valid JSON now also stops `runs`, `runs clean`, `runs report` and
`check`, which read the file's `state` section to know where the history is.

**New:** package `store` is where a run's state, lock and audit log are kept: a `store.Store` gives each action and target
a `store.Dir`, and the engine and the cli reach state, lock and history only through it. The directory of files that a tool
used so far is its local implementation, `store.Local(base)`, unchanged in layout and behaviour: `--state-dir`, the lock
file, `state.json` and `audit.jsonl` are as they were, and a tool that doesn't use the new API changes nothing. The engine
takes a `store.Dir` as `Options.Dir`, which replaces `StatePath` and `AuditPath` when set; both still work, as
`store.Files(statePath, auditPath)`. `engine.ErrLocked` is `store.ErrLocked`. A store whose lock can be lost (a lease in a shared store) says so through `store.Lease`, and the run stops with the new `engine.ErrLockLost` (`store.ErrLost`; exit code 4, as for another run in progress) and undoes nothing. Saving state, removing it and rewriting the audit log are methods of the `store.Lease`, which refuses them once it is lost, so a run that was too slow can't write over the one that took the lock. `engine.ChangesOf` takes a `store.Audit` and a
context instead of a path (it is new since the last release).

**Needs:** a program that calls `engine.LockState` and uses the `*os.File` it returned: it now returns an `io.Closer`. Closing
it still releases the lock.

**Needs:** a tool that reads exit codes: a refusal by a target's rules exits with the new code 9 (`not-allowed` in the JSON
end event). Nothing else changes for a targets file without `rules`.

**New:** a target can say who may change things on it with `rules`: `run` (users and OS groups, for all actions or by
action prefix such as `postgres role`), `approve` (who may approve its plans, checked again at `apply`) and
`override_window` (who may use `--outside-window`). They are checked before any step of a run, `--resume`, `apply`,
`--revert` and the undo of `--undo-on-failure`; a dry run, `--plan`, `check`, `runs`, `docs` and `config show` stay open,
and `config show` lists the rules. A refusal is recorded in the audit log (a line with `"run":"refused"`, listed by `runs`
as `refused`) without starting a run. Bad rules are refused when the file is read; a user or group the machine doesn't know is
a warning. This is a guard rail and an audit on machines the team trusts, not access control. See
[Who may change what](guides/teams.md#who-may-change-what). Engine API: none; `cli.ExitNotAllowed` is the new code.

**New:** a fourth kind of secret reference, `vault:mount/path#field` (for example
`vault:secret/pgops/admin#password`), read with the HashiCorp Vault CLI (`vault kv get -format=json`), so Vault's own
login, `VAULT_ADDR` and namespace settings apply. It is accepted everywhere a reference is: the targets file,
parameters and executors. Nothing changes for a tool that doesn't use one; `secret.IsRef` now says yes to
`vault:`. See [Secrets in Vault](guides/secrets.md#secrets-in-vault).

**Changed:** when a `mysqlexec` statement is cancelled (a step's timeout, Ctrl-C), the call now returns once the
server has ended the statement, as `mssqlexec` and `sqlexec` already did, not as soon as `KILL QUERY` was sent. That
takes a few milliseconds more, at most 5 seconds; if the server hasn't ended it by then, the error says the
statement may still be running.

**Needs:** `--revert` is a flag of every action now, so an action with a parameter called `revert` is refused when
the tool starts: rename the parameter.

**New:** a step can say how to undo what it does, and a run can be undone. `engine.Undo(step, undo)` gives a step
its undo (a step like any other, with its own check and apply; `engine.Manual` has an `Undo` field), and
`<tool> ... --revert RUN` runs the undos in reverse order for the steps that run changed (not the ones it found
done), as a run of its own: locked, resumable with `--revert RUN --resume`, in the audit log, `runs`, `runs show`
and the change record, and held to the target's window, reason, `confirm` and plan rules (`--revert RUN --plan FILE`
plans it). A step with no undo is reported as `not-undone`, and the revert exits 1. The audit log's start line and the
start event have a `reverts` field, and `runs show --output json` has `reverts` and `reverted_by`; the webhook's
messages have `reverts`. Engine API:
`Undo`, `UndoOf`, `Revert`, `ChangesOf(ctx, audit, runID)`, `Options.Reverts`, `Env.NotUndone`, `NotUndone`. Nothing changes for a tool
that declares no undos. `--undo-on-failure` undoes a failed run's changes the same way; it is off by default, and a
parameter called `undo-on-failure` is refused too.

**New:** package `processtest` tests a whole action in a Go test: it runs the action through the real `cli` and
`engine` in a temporary state directory, as a run, a dry run or a resume, answers manual steps and gates by name,
scripts steps that fail a number of times (`processtest.NewStep`), and asserts on each step's result, the exit
code and the audit log. Nothing changes for a tool that doesn't use it. See [Testing a whole
action](guides/testing.md#testing-a-whole-action).

## v0.9.0

From v0.8.0.

**Needs:** a system named `check` or `runs` is now refused when the tool starts, as `help`, `completion`
and `docs` already were: `check` and `runs` are commands of the tool itself. Rename the system. `zoidberg
new` refuses both names too. A tool whose exit-code handling lists the codes should know the new ones, 6 and 7.

**New:** `<tool> check` runs the checks of every action, as `--dry-run` does, and says for each whether
it is in place, would change something (and which steps), or couldn't be checked (and why). It exits 0 when
everything is in place, 5 when something would change, and 6 when an action couldn't be checked (a check
failed, or a run of it is in progress), which takes precedence over 5, or when every action was only "not checked". `--target` gives the values of
actions with parameters, `--action "site release"` narrows it, and `--output json` writes one object per
action. It writes no state, audit log or run history, and takes a shared lock on an action for an instant, to see whether a run holds it. A run's attempt to lock now waits up to about 50 ms for a lock that is only taken for an instant, before it fails with exit 4 (and so does `runs clean`). `cli.ExitCouldntCheck` is the new
exit code.

**New:** `<tool> runs show RUN --output markdown` (or `md`) writes a run as a Markdown change record for a ticket or
a postmortem: who started it and why, when, the result, each step's result and time, who confirmed a manual step or
gate, each resume, and the errors. Text from the audit log can't make Markdown of its own. `runs show --output json`
now has a `process` field on each audit line, the fingerprint of the steps that ran, as the audit log already held;
new fields don't change the schema version.

**Needs:** a system named `plan` or `apply` is refused when the tool starts, and a parameter named `plan` is refused as a
flag every action takes: `plan` and `apply` are commands of the tool itself, and `--plan` is a flag. `zoidberg new` refuses
the system names too. Rename them. A tool whose exit-code handling lists the codes should know 8 as well.

**Needs:** a parameter named `outside-window` is refused when the tool starts, as `reason` and the other flags every
action takes already were: `--outside-window` is one of them now. Rename the parameter.

**New:** a target in the targets file can have `windows`, when runs that change things are allowed against it:
`{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}` (the zone is an exact IANA name; `CET`
or `europe/berlin` is refused, with the right name suggested). Outside every window, a run is refused
before any step runs, with the new exit code 7 and a message that says when the next window opens; `--outside-window`, with
`--reason`, runs anyway. Dry runs, `check`, `runs`, `docs` and `config show` are always allowed. The override is recorded:
`"outside_window":true` on the audit log's start line and the JSON start event, `outside_window` in `runs --output json`
and the webhook message, `[outside the window]` in `runs`, and a `Window` row in the change record. See [Maintenance
windows](guides/safe-production-changes.md#maintenance-windows). In the engine, `Options.OutsideWindow` records it, and `Event` and the
audit record have the field. The cli now imports `time/tzdata`, so a window's zone works where the machine has no time zone
database; it adds about 460 KB to a tool's binary.

**New:** approved plans, for changes that need a second person. `--plan FILE` on any action does the dry run and saves it
as a plan; `<tool> plan show FILE` prints it and `<tool> plan approve FILE` approves it, refusing the person who planned
it; `<tool> apply FILE` runs that plan and nothing else, after checking again that the steps and the target's values are
the same, that nothing a step was planned as done would change now, and that no step would make another change than
the plan shows; `apply FILE --resume` continues an apply that failed part-way. A plan expires after a day, or after the target's
`plan_expires_after`; a target with `"require_plan": true` refuses a plain run. A refused plan, or a target that needs
one, exits with the new code 8. The audit log's start line, the JSON start event, `runs show` and the change record say
who planned and approved the plan, and `runs show --output json` has a `plan` object. It is a process control, not a
cryptographic guarantee; see [Approved plans](guides/safe-production-changes.md#approved-plans). In the engine, `Options.Plan` and
`Options.NoChange` carry a plan's reference and the steps it found done, `ErrNotApproved` is what a step in `NoChange`
fails with, and `Env.Observe` receives every event even when the results are printed.

## v0.8.0

From v0.7.0.

**Needs:** nothing. PostgreSQL code that uses `sqlexec.Step`, `Query`, `Executor` and `Fake`
builds as it did: they are aliases of the types in the new package `sqlstep`.

**New:** package `sqlstep` has the SQL steps and the fake with no database driver in them. A tool
that only uses MySQL or MariaDB (`mysqlexec`) or SQL Server (`mssqlexec`) used to compile and
download the PostgreSQL driver, because its steps were `sqlexec.Step` values. To drop it, build
the steps with `sqlstep` instead and stop importing `sqlexec`:

```go
// before
step := &sqlexec.Step{CheckQuery: sqlexec.Query{SQL: "..."}, Exec: db}
// after
step := &sqlstep.Step{CheckQuery: sqlstep.Query{SQL: "..."}, Exec: db}
```

Rename `sqlexec.Executor`, `sqlexec.Fake` and `sqlexec.Call` (which a `Fake`'s `Func` takes) the same way, import
`github.com/PMGCorp/zoidberg/sqlstep` where you imported `sqlexec`, and run `go mod tidy`:
`github.com/jackc/pgx/v5` leaves your `go.mod`. A tool that also uses PostgreSQL keeps `sqlexec`
for its `Open`, `Ident`, `Literal`, `Role`, `Grant` and `ScramSHA256`.

**Breaks or changes:**
- **`httpexec` errors show the URL without user information, query values or fragment.** A
  status error, the HTTP client's error for a dropped connection, a refused redirect or a
  timeout, and an `Executor`'s own message used to quote the request's URL, with only a password
  hidden. They now show `https://api.example.com/items?page=...&limit=...`: the query's keys,
  never its values, and what a server echoes of the URL in an error body, as in `Cannot GET /items?access_token=...`, loses the query's values, the password and the fragment too (four characters or longer). Code or alerts that match on error text containing a query value need to
  match on something else. `StatusError.URL` holds the same form; `errors.As` and `errors.Is`
  still reach `StatusError` and the underlying error. A check that cut a query out of an error
  by hand, as the guide's paging example did, no longer needs to.

- **`--version` works in every tool.** A tool built with a plain `go build`, with no tag and
  no release setup, said `unknown flag: --version`. It now prints `(development build)`, or the
  version Go made from the commit when it was built in a git checkout. A tool that already had a version prints it as before.
- **Invisible characters are escaped where text from a file or a server is printed.** The
  zero-width and bidirectional controls (`\u200b`, `\u202e`), the other Unicode format
  characters and the line and paragraph separators show as `\u200b` and so on in a manual
  step's instruction, a gate's plan, `docs`, `runs`, `runs show` and `runs report`, as control
  characters already did. The zero-width joiner and non-joiner stay as they are: emoji and
  several scripts need them.
  `--output json` keeps the text exact. A `DOCS.md` whose instructions held such characters
  needs regenerating: `go run . docs > DOCS.md`.
- **`zoidberg init example.com/ops`** is still refused as a tool name, and now says to type
  `zoidberg init ops --module example.com/ops`.

## v0.7.0

From v0.6.0.

**Needs:** nothing.

**New:** `zoidberg new <system> <resource> <action> --from runbook.md` makes the action from a
Markdown runbook, with one manual step for each step of it. See
[Start from a runbook](guides/from-a-runbook.md). Check the instructions it copies
for secrets before you commit them.

**New:** `<tool> runs report` ranks the manual steps by the time people spent on them. See
[Which manual step to automate next](guides/run-history.md#which-manual-step-to-automate-next).

**Changes:** the audit line of a manual step or gate that asked has a `kind` field, `manual` or
`gate`. Anything that reads `audit.jsonl` and rejects unknown fields needs to allow it. Lines
written before have none, and every release reads them: `runs report` reads such a confirmed
step as manual unless it has `"yes":true`, and says so.

## v0.6.0

From v0.5.0.

**Needs:**
- **Regenerate `DOCS.md`.** Its table of flags has a row for `--reason`; `docs --check` fails
  until it is regenerated.
- **Rename an action parameter called `reason`.** Every action now takes `--reason`, so `New`
  panics on a parameter of that name, as on any flag every action takes.

**Breaks or changes:**
- **`runs` has a `REASON` column,** after `VALUES`, and `runs --output json` a `reason`
  member. A script that reads the text columns by position still finds the old ones where they
  were.
- **An HTTP step's 429, and 503 with `Retry-After`, are errors even with a `Done`.** `Done`
  used to get them like any status. With `Attempts`, the next attempt now waits as long as
  `Retry-After` says, up to an hour.
- **New step results,** for steps that wait: `waiting`, `waited` and `would-wait` in the text
  output and JSON events, and `waited` in the audit log and `runs show` too. A reader of
  `--output json` that lists the results should know them; `v` stays 1.

**New, nothing to change:** `--reason` on every action, and two keys for a target in the
targets file: `require_reason` and `webhook` (see [Reasons and
webhooks](guides/targets.md#reasons-and-webhooks)). `engine.Options.Reason` records a
reason, `engine.Options.Started` is called once a run holds its lock, and `engine.Operator`
names the user the audit log records. `engine.Limits` has `Poll` and `Within` for a step that
waits for a job to finish, and `engine.RetryAfter` sets the wait before the next attempt. An
HTTP step saves parts of a response as outputs (`httpexec.Output`, `Step.Outputs`,
`Step.CheckOutputs`), and a request can be filled in from earlier outputs when the step runs
(`Request.Prepare`). `docs` lists them. `engine.NoRetry` marks an error a step's `Attempts`
don't retry. An HTTP step gets an OAuth2 token with client credentials
(`httpexec.ClientCredentials`, `Step.OAuth2`), and a request can put secrets in its URL, query
or body (`Request.SecretRefs`, `Request.Secret`), redacted wherever the request's secrets are,
the URL included.
`mysqlexec` runs SQL steps on MySQL and MariaDB (see [MySQL and
MariaDB](guides/sql.md#mysql-and-mariadb)). Its driver,
`github.com/go-sql-driver/mysql`, is downloaded only by a process that imports `mysqlexec`.
`mssqlexec` runs them on SQL Server (see [SQL Server](guides/sql.md#sql-server)); its
driver, `github.com/microsoft/go-mssqldb`, is downloaded only by a process that imports it.

## v0.5.0

From v0.4.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text changed: it opens with a table of the flags
  and one of the exit codes, lists what each step does under it, and shows a step's limits in
  parentheses after its name. `docs --check` fails until it is regenerated; nothing else in a
  tool made by `zoidberg init` v0.4.0 needs changing.

**Breaks or changes:**
- **Reserved name.** A parameter can't be named `exit-code`: `cli.New` panics on it. It is the
  new `--exit-code` flag. Rename such a parameter. A parameter named `version` still works:
  `--version` belongs to the tool's root command only.
- **Methods that now mean something.** A step type of your own that already has a
  `Describe(context.Context, *engine.Env) (string, error)` method now has its result shown
  under the step in dry runs and gate plans, and one with a `Doc() string` method in
  `DOCS.md`. If such a method returns something else, such as text that may be secret,
  rename it.
- **`DOCS.md` shows more of each step**: commands, SQL, request URLs (without their user,
  password, query values or fragment) and file paths, and secret references, never their
  values. A `Build` that reads a secret, for example from the environment, and puts it in a
  step would put that machine's value in `DOCS.md`: give the step a reference instead.
  Paths under the temporary and home directories show as `$TMPDIR` and `~`.
- **The state directory is made.** A run whose `Options.StatePath` is in a missing directory
  now makes it, with mode 0700, instead of failing to open the lock. A run's lock is kept
  only on the lock file still at its path, so `runs clean` can remove a run directory safely.
- **Audit logs can be rewritten.** `runs clean` removes old runs' lines by writing a new
  `audit.jsonl` and renaming it over the old one, under the run's lock, keeping its owner,
  group and mode. A run still only appends. Something that follows the file by its open
  handle, such as `tail -f` or a log shipper, must reopen it by name (`tail -F`) to see lines
  written after a clean. While a clean holds a run directory's lock, a run of that action
  exits 4 as if another run held it; a cron job that retries on 4 already copes.
- **`runs` order.** `runs` orders the actions' histories by the time of their last line, not
  the file's modification time, so a copied or touched log no longer jumps ahead.

**New, nothing to change:** `runs clean`; a dry run's description of what each step would
change (`engine.Describer`; `changes` in the JSON step event); `--dry-run --exit-code`, which
exits 5 and ends with the result `would-change` when a step would change something;
`Env.WouldChange`, the count of steps a dry run found would change; `sqlexec.Step.Change`, what
a dry run shows the step would run; `engine.Documented`, `engine.Purpose` and `Action.Examples`
for `docs` and `--help`; `cli.Version`, and `--version` for every tool built with a version (a
release build's ldflags, or `go install` of a tagged version); `zoidberg release-setup`, which
adds the release setup `zoidberg init` now writes to a project made before; `engine.LockState`.
The JSON event schema version stays 1.

## v0.4.0

From v0.3.0.

**Needs:**
- `go mod tidy`. zoidberg now requires `golang.org/x/crypto` v0.59.0, which fixes advisory
  GO-2026-5932, so `x/sys`, `x/term`, `x/text` and `x/sync` move up as well.

**Breaks or changes:**
- **Passwords in target settings.** A setting holding `pass=` or `passwd=` is now refused, as
  `password=` already was, when the key starts the value or follows a character that isn't a
  letter or digit (`user=u;pass=x`, but not `bypass=on`). Move such a value to the target's
  `secrets`, as a reference.
- **Control characters in text output.** `runs`, `runs show`, a gate's prompt and plan, a dry
  run's text and the `Error:` line now show control characters from stored text as escapes,
  such as `\x1b`. A script that scrapes the text output sees the escapes; `--output json`
  keeps the exact text.
- **Cancelled commands.** A shell command or script that is cancelled (a SIGINT or SIGTERM sent
  to the tool alone, or the new timeouts) is now stopped with every process it started that is
  still its descendant, not alone; a Ctrl-C typed in the terminal reached them already. A
  step that started a background process and was then cancelled no longer leaves it running.
  A service started by a step that finished is not affected.
- **Cancelled SQL.** A cancelled `sqlexec` statement is now cancelled on the server too.
  Before, one waiting on a lock went on waiting, and ran, once it got the lock.

**New, nothing to change:** timeouts and retries (`engine.Limit`); ready-made steps
(`files.Dir`, `files.File`, `files.Absent`, `sqlexec.Role`, `sqlexec.Grant`). JSON events
gain `attempt` and `wait`, and a `retrying` result, for steps with retries; the event schema
version stays 1. `docs` lists a step's limits, so `DOCS.md` changes only for actions that
use them.

## v0.3.0

From v0.2.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text changed: the parameter tables gain a Type
  column, and `config show` is described with targets. `docs --check` fails until it is
  regenerated.

**Breaks or changes:**
- **Reserved names.** A system can't be named `runs`, and a parameter can't be named
  `config` or `target`: `cli.New` panics on them. They are the new `runs` command and the
  `--config` and `--target` flags. Rename such a system or parameter.
- **New audit lines.** Each invocation of a run now writes a start line (`"run":"start"`,
  with the user and whether it resumes) and an end line (`"run":"end"`, with the result). They
  have no `step`. A program that reads `audit.jsonl` and expects a step on every line must
  skip them. Step lines are unchanged.
- **`SameRun` changes which values name a run.** A parameter marked `SameRun` is left out of
  the key for state, the lock and `--resume`. Marking one, or unmarking it, moves the action's
  runs to another directory: an unfinished run started before the change can't be resumed
  after it. Finish or abandon such runs first.
- **Gates on resume.** A resumed run whose parameter values differ from the ones a gate was
  passed with asks that gate again. Only `SameRun` parameters can differ on a resume.
- **A gate nobody can answer** (no terminal, or `--non-interactive`, without `--yes`) now fails
  before its checks run to build the plan, and its `ask` event carries only the gate's
  `Summary`, not the plan.
- **`zoidberg init`** refuses a module path the go command reserves, or one that is a standard
  library package.

**New, nothing to change:** typed parameters (`Type`, `Choices`, `Validate`); `SameRun`;
targets and `--target`/`--config`; `runs` and `runs show`; `Env.Target`.

## v0.2.0

From v0.1.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text describes the new flags and the exit codes.
- **Update `main` for the exit codes.** A tool made by `zoidberg init` v0.1.0 exits 1 for every
  failure. To get the codes (2 for a wrong command line, 3 when a step needed a person, 4 when
  another run holds the lock, 129, 130 and 143 for signals), end `main` with:

  ```go
  os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
  ```

**Breaks or changes:**
- **Reserved names.** A parameter can't be named `yes`, `allow-changed`, `non-interactive` or
  `output`: `cli.New` panics on them. They are the new flags.
- **Resuming a v0.1.0 run.** Runs now record the process's fingerprint (`Action.Version` and the
  step names), and `--resume` refuses a run whose steps changed unless given
  `--allow-changed`. A run started by v0.1.0 has no fingerprint: it resumes, with a warning
  that changes can't be detected.
- **Shell output is cut at 1 MiB.** `shell.Exec` keeps only the first 1 MiB of a command's
  stdout and of its stderr, with no marker. A Go step that reads a command's output through
  it sees only that much, and so does the output an apply prints; `shell.Step`'s check uses
  only the exit code. Filter in the command, for example with `grep`, to read less.
- **Step names** must be valid UTF-8: a run refuses to start with one that isn't.
- **`shell.ExitError`** gains `Signal`, naming the signal that killed the command; `Code` is -1
  then, as before.
- **SIGHUP** (a dropped ssh session) now cancels the run like SIGINT and SIGTERM: the step is
  recorded as failed and `--resume` continues it. A signal the tool started with ignored, as
  under `nohup`, stays ignored.

**New, nothing to change:** manual steps and gates, whose questions go to stderr
(`Env.Prompt`) so stdout keeps only results; outputs between steps; `script.Step`;
`--output json` events, `--non-interactive` and `--yes`; `shell.EnvRunner` and `RunEnv`.

## v0.1.0

The first release.
