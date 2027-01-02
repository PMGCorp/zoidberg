# Undoing a run

A change that went wrong, or turned out to be unwanted, can be undone by the same tool: each
step says how to undo what it does, and `--revert RUN` runs those undos, in reverse order, for
the steps that run changed.

A step's undo is an ordinary step. `engine.Undo(step, undo)` gives a step its undo; the undo has
its own `Check` ("is it undone?") and `Apply`, so undoing is safe to repeat, shows in a dry run, and
can be any executor's step. These steps of the demo publish a site, and each says how to take its
part down:

```go
					engine.Undo(files.Dir("create-dir", dir), files.Absent("remove-dir", dir)),
					engine.Undo(files.File("write-page", page, "<h1>notes</h1>\n"), files.Absent("remove-page", page)),
					engine.Undo(&shell.Step{
						StepName:  "publish",
						CheckArgv: []string{"test", "-f", published},
						ApplyArgv: []string{"sh", "-c",
							`[ -n "$DEMO_PUBLISH_OK" ] || { echo "publish target unavailable (set DEMO_PUBLISH_OK=1)" >&2; exit 1; }; touch "$1"`,
							"sh", published},
					}, files.Absent("unpublish", published)),
```

An undo's `Check` must say "undone" when the step never ran ("the role is absent", "the file isn't
there"), which is what `files.Absent` does. A step that is done by a person can be undone by a person: give
a `Manual` step its undo in its `Undo` field, and an undo can be a `Manual` step too, whose instruction
the revert shows and waits for. `docs` lists each step's undo.

A step with no undo is left as it is by a revert, so when an action declares an undo for some steps only, the
tool names the others before anything changes, such as `no undo is declared for send-welcome, tell-team:
--revert would leave what they change`:

- a dry run, as a `note:` line on stderr after the steps;
- a gate's question that shows the plan, as its last line, for the steps it shows;
- `plan show`, after the steps.

It names the steps that would change something, never a gate or a wait. An action that declares no undo at all
gets no such line in a dry run or a gate, and `plan show` says `no step of <action> declares an undo`.
`plan show` reads the undos from your tool's steps: when those are no longer the plan's, it says it can't tell.
A revert, and a revert's plan, say nothing of it.

```console
$ tool --target prod notes site publish --reason "CHG-1235 publish the notes"
on target prod
skipped     create-dir
applied     write-page
applied     publish
$ tool runs --limit 1
STARTED              ACTION              TARGET  RESULT  USER   RUN       VALUES  REASON
2026-11-24 19:00:00  notes site publish  prod    ok      alice  3f2a9c1d          CHG-1235 publish the notes
$ tool --target prod notes site publish --revert 3f2a9c1d --dry-run
undoing run 3f2a9c1d-5b7e-4c21-9a0e-6d84b2f1c0a7
on target prod
would-apply undo publish
would-apply undo write-page
$ tool --target prod notes site publish --revert 3f2a9c1d --reason "CHG-1236 take the notes down again"
undoing run 3f2a9c1d-5b7e-4c21-9a0e-6d84b2f1c0a7
on target prod
applied     undo publish
applied     undo write-page
$ tool runs --limit 2
STARTED              ACTION              TARGET  RESULT                USER   RUN       VALUES  REASON
2026-11-24 19:10:00  notes site publish  prod    ok (undoes 3f2a9c1d)  alice  8b41e6a0          CHG-1236 take the notes down again
2026-11-24 19:00:00  notes site publish  prod    ok                    alice  3f2a9c1d          CHG-1235 publish the notes
```

- **What is undone.** `--revert RUN` takes the ID of a run (or the start of it) from `runs`, with the
  target and the values the run had, since each has its own history. It undoes only the steps that run
  *changed*: the ones it applied, and the manual steps a person did in it. A step the run found already done
  wasn't its change, and is left alone (`create-dir` above). A step that failed isn't undone either: where it may have
  changed something, nobody can know what it did, so the revert says so (`note: ... failed in that run and may have changed
  something`), and you check it by hand. When it is the only step that did anything, the revert says there is no
  finished step to undo, and gives the same note. The undos run in the reverse of the order the run changed the steps in, as its audit log
  records it, even if the process has been reordered since; a step the process no longer has is reported as
  not undone. The steps are named `undo <step>`. `--revert RUN --dry-run` shows what would be undone and changes
  nothing.
- **A revert stopped at its questions leaves a failed run as it was.** The run's state is kept until the revert
  starts its first undo. Answer no, or give no answer, at the target's `confirm`, at the question under **Newest
  first** or at a manual undo that comes first, and the run can still be continued with `--resume`, or reverted
  later; so can a run whose revert has no step it can undo. The revert's state takes its place when the first
  undo starts, its check included (so also when that check fails), or when the first manual undo is answered
  yes: from then the run can't be resumed, and the revert says so. It also says so of a newer run that didn't
  finish and had its state there. Applying a revert's plan is the exception:
  `apply` puts the revert's state there as it starts, and says so then; `apply FILE --resume` goes on with the
  revert.
- **A revert has none of the run's outputs.** An undo gets the same parameters as the run, and only the outputs that
  the revert's own steps set, with `--undo-on-failure` too. An undo that needs an ID the
  run was given must find it again, by name or tag. A script step can
  [answer for its own undo](script-steps.md#undoing-a-script-step).
- **A step with no undo**, or one the action no longer has under that name, is reported, as `not-undone`, and
  the revert goes on with the others. It ends with
  exit code 1 and says which steps it couldn't undo, since a revert that left changes behind is not a
  success.
- **A step that may be half done is named**, not undone: the revert says to check it by hand. That is a
  step that failed and may have changed something, a manual step that was answered no, and a step that did one
  of those and that a resume then found done, which the run may have done itself.
- **A killed run** (a lost machine, `kill -9`) has no end in the log, and the step it was in may be half done:
  the revert names it, as one that may have changed something. That is the first step, in the tool's order,
  that the log doesn't show completed. A [gate](../concepts.md#manual-steps-and-gates) or a
  [waiting step](timeouts-and-retries.md#waiting-for-a-job-to-finish) changes nothing and
  isn't named, except a waiting step whose check is its change ([`check-is-apply`](linting.md#check-is-apply)).
  When the steps the tool gives now aren't the ones the run had, the revert can't tell which step it was, and
  names the last one the log shows finished. While the run is still going, a dry run says it is in progress,
  and a revert stops at the lock.
- **A revert is a run.** It takes the action's lock, keeps its state, writes the audit log, and shows in `runs`
  and `runs show`, which say which run it undoes and which runs undid a run; a revert that didn't end `ok` is
  listed as `revert tried`, with how it ended (the [change record](run-history.md#run-history) has `Undoes`,
  `Undone by` and `Revert tried` rows). The target's window, `require_reason`,
  `confirm` and webhook apply as for any change. A revert that stops part-way is continued with
  `--revert RUN --resume`, which asks the manual undos again and skips the undos already done. A plain
  `--resume` refuses to continue a revert, and says how. A revert that stopped before its first undo started has
  nothing to continue: give `--revert RUN` again. Reverting twice finds everything undone and
  skips it; a revert can't be reverted (run the action again).
- **Newest first.** A revert undoes what the run changed, so it is refused (before anything changes) when a
  later run's change is still there in a step the revert would undo: what is there now is the later run's, and
  the message names it (`run 8b41e6a0 changed write-page after run 3f2a9c1d ...; revert run 8b41e6a0 instead`).
  Revert the runs newest first. A later run doesn't stand in the way for a step it only found done, for a step
  with no undo (the revert leaves that one alone anyway), or for a change a revert of that run has since
  undone. A revert that stopped part-way counts only for the steps it did undo.
- **Newer runs with other values are asked about.** The refusal above reads the history of the same action and
  values. A run with other values, or of another action, has its own history, and undoing an earlier run can
  take its change away too: after `--good v41` and then `--good v40`, undoing the first puts back the version
  from before both. When the action being reverted declares
  [`Touches`](../concepts.md#locking-what-an-action-changes), the revert also reads those histories for newer
  runs that touched the same thing and whose change is still there, and asks before anything changes:

  ```text
  Newer changes to what run 3f2a9c1d touched are still there:
    run 8b41e6a0, service deploy rollback by you at 2026-12-31 14:02 UTC, with good=v40 service=checkout; shares service checkout
  Undoing run 3f2a9c1d may take those changes away.
  ```

  It is a [gate](../concepts.md#manual-steps-and-gates), not a refusal, since two runs that touched one thing
  don't always get in each other's way: a person answers, `--yes` passes it (and the question is still
  printed), and a run that can't ask exits 3 with nothing changed. A dry run shows the question, a plan of the
  revert records it, and `apply` refuses when a run has made a newer change that the plan doesn't name.
  `--resume` of the revert asks again only about a run it hasn't asked about. When a history has no value for
  the parameter that names the thing, the question says the value is unknown. A newer history of an action the
  tool no longer has gets a note and no question. A history that may matter and can't be read stops the revert
  with exit 1, also with `--yes`. A revert stopped at the question leaves a failed run to be resumed.

  It can't see runs that keep their state in another store, actions without `Touches` (theirs or the reverted
  one's), changes made by hand or by another tool, what a revert of an older run changed, runs on a target that
  has since been renamed, runs of a composite that no longer uses the action at all, or a newer step that failed
  or was found done. Which run is newer goes by the clocks of the machines that ran them.
- **With approved plans.** A target that needs a plan needs one for a revert as well: `--revert RUN
  --plan FILE` saves the revert as a plan, `plan show` says which run it undoes, `plan approve` and `apply FILE`
  work as for any plan, and `apply` undoes that run and nothing else. A plain `--revert` is refused with
  the same hint as a plain run.

**Undo on failure.** `--undo-on-failure` (on an action, and on `apply`) makes a run that fails at a step undo
the steps it changed so far, in reverse order, as a revert of that run, which is a run of its own in the history.
Such a run says at its start what the flag would leave: `note: no undo is declared for send-welcome:
--undo-on-failure would leave what it changes`, naming every step without an undo but gates and waits, since
nothing is checked yet, or `note: no step of <action> has an undo, so --undo-on-failure would undo nothing`.
It is off by default, since a half-done change is often better fixed forward: fix the cause and `--resume`, which
continues the run and doesn't redo what it did. Use the flag when a half-done state is worse than none, such as a
rollout that must not be left on half the servers, and the steps have undos. A run that was undone can't be
resumed (the revert replaced its state): run the action again. The step that failed halfway isn't undone,
and the run says to check it by hand, as a revert does. A refused manual step or gate, a run that
couldn't ask, a stop by a signal, and a failure before any step changed something don't undo anything. If an undo
fails, the error says so, and `--revert RUN --resume` continues it; that is so also when the first undo's check
fails, since the run's state is replaced as that undo starts. On a target with `confirm: true` it asks that
question first, as a revert there does (`--yes` answers it). If the undo stopped before then (a manual undo that
couldn't be asked, or its lock lost as it was taken), the run is as it was, and the error says to resume it, or to
undo it with `--revert RUN`. On a target that needs an approved plan (`require_plan`) the undo is gone on with by a plan of
a new revert, which leaves alone what is undone already, and the error names those commands. A parked one has to be ended
with `--abandon` first, and its wait then starts again. A parked run or revert that a plan started goes on with
`apply FILE --resume`, and the refusal over it says so. A run with no step that can be undone is left as it was too. The undo is a run of its own: the target's
webhook gets the failed run's end, and then the undo's start and end (with `reverts`). An approved plan whose
apply failed and was undone is spent: `apply` says so and to make a new plan. `--undo-on-failure` doesn't apply to a dry
run, a plan or a revert.

The flag doesn't undo over a newer change. When another run has since changed something this one touched (the
question under **Newest first**), nothing is undone, also under `--yes`: the run fails as it would without the
flag and can be resumed, and it names the newer run and the `--revert ID` command that asks. Do one or the
other: once that revert has started an undo, the run can't be resumed. `--output json` has
it as an `ask` and a failed `step` named `newer changes ...`, and the target's webhook gets an end that says the
undo was not started.

Undoing is only as good as the undos: a step that deletes data can't always bring it back, and the undo of a
database change is a new change. Write undos for the steps that can have them, and use the revert for a
change that is wrong now. A change that is half-done is often better fixed forward and continued with
`--resume`: revert when the change itself is unwanted.
