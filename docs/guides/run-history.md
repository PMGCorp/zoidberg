# Run history

Every run of every action is in its audit log, and `runs` lists them, newest first. Here are
two failed deploys, each started with a `--reason`: a run that failed at `upload` and was
resumed with the token and `--yes`, and a deploy of 1.3.9 (your login appears where these show
`you`):

```console
$ go run ./examples/guide runs
STARTED              ACTION               TARGET  RESULT              USER  RUN       VALUES                  REASON
2026-11-22 19:39:22  site release deploy  -       failed at announce  you   fc2b0a17  notice=5 version=1.3.9  CHG-1230 roll back
2026-11-22 19:39:20  site release deploy  -       failed at announce  you   d2e68430  notice=5 version=1.4.0  CHG-1234 release 1.4.0
$ go run ./examples/guide runs show d2e68430
run      d2e68430-b18a-4eb1-938d-ed6d7c50db72
action   site release deploy
values   notice=5 version=1.4.0
started  2026-11-22 19:39:20 by you
took     1s from first start to end, under 1s of it in its 2 attempts
reason   CHG-1234 release 1.4.0
result   failed at announce
steps:
  19:39:20  started     by you: CHG-1234 release 1.4.0
  19:39:20  applied     releases-dir
  19:39:20  applied     build
  19:39:20  failed      upload: env:GUIDE_UPLOAD_TOKEN: the variable is not set
  19:39:20  ended       failed
  19:39:21  resumed     by you: CHG-1234 with the token
  19:39:21  resumed     releases-dir
  19:39:21  resumed     build
  19:39:21  applied     upload
  19:39:21  confirmed   go-live (--yes, you)
  19:39:21  failed      announce: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
  19:39:21  ended       failed
            not started make-current
continue it with: guide site release deploy --notice=5 --version=1.4.0 --resume
```

- **`runs`** shows when each run started, the action, the target, the result and the step it
  failed at, who started it, the start of its ID, its values and its first `--reason`.
  `--action` keeps the runs of one action, or of all actions under a system or resource
  (`--action "site release"`); `--target` and `--result` (`ok`, `failed`, `parked` and
  the other words of [`runs export --result`](#exporting-runs-for-an-audit)) filter too, and `--limit` (20 by default, 0 for all) caps the list. `--change CHG-1234` keeps the
  runs made under that [change ticket](targets.md#reasons-and-webhooks), as it was given: a run counts if any of its
  invocations did, and the REASON column starts with `[CHG-1234]` for a run that has one.
- **`runs show RUN`** takes an ID, or enough of its start to name one run. It shows each
  invocation's start (who started it, and why), every step's result with its error and who
  answered, and how each invocation ended. A run that isn't over has a `now` line: `running`
  and the step it is at, `stopped` when it wrote no end and nothing holds its lock, `waiting`
  for the person who may confirm, or `unfinished` when that can't be told. The steps a run
  didn't reach are listed as `not started`, when the tool's action still has the steps that
  ran. When the run's state still holds it, it ends with
  the command that continues it: the run's values as flags, except those its target sets,
  and the `--state-dir` and `--config` that `runs` was given.
- **A revert is `not-undone`** when it ran to its end and left a step as it was, because the step has no undo, or
  the action has no step of that name now: it exited 1. `runs show` names each such step. In JSON and in the export, `result` is `not-undone`.
- **A run is `unfinished`** when its last invocation started and wrote no end: it is still
  running, or it was killed (`runs show` says which). A log written by an old version of zoidberg, before audit logs had start and end lines, lists with
  the user blank, and with no result unless a step failed.
- **How long it took.** `runs show` has a `took` line: from the run's first start to the last line the run wrote itself,
  so an answer or an abandon added later doesn't count. With time at gates or
  manual steps it says how much of it that was, and a run with several attempts says how much was inside them
  (`3h2m0s from first start to end, 4m12s of it in its 2 attempts`). A run that wrote no end says `at least` that long, or
  `still running` when it holds its lock. A step's line ends with its time (`(took 2m10s)`, or `(4m3s to answer)` for a gate
  or a manual step someone answered); a finished step with none took under a second, was skipped, was done in an earlier attempt, was waited for (it says
  `after 30s`), was marked done, or had its clock step back.
  A step's time is [counted from the step before it](#how-long-a-step-took-last-time), so a local answer's includes the checks
  that made the question's plan, and a step that was running when the process was killed has none. When the clock stepped
  back during a run, the run shows no total. The change record shows the same numbers. A run opened in `runs watch` has one row for each step, with the time of all its attempts together.
- **`runs show RUN --output markdown`** (or `md`) writes the run as a Markdown change record
  for a ticket, a wiki or a postmortem. It has the action and target, who started the run and
  why (`--reason`), when it started and ended (in UTC), its result, the run's ID and the
  fingerprint of its steps, and the values. Each step is a row: its result in words (`done`,
  `already done`, `done in an earlier attempt`, `failed`, `refused`, `confirmed`), how long it
  took, and who confirmed a manual step or gate. A resumed run has a section for each attempt,
  with who started or resumed it and when, and the errors are listed at the end. For a change
  ticket, run `./guide runs show d2e68430 --output markdown` after the deploy and paste the
  output. The audit log has no step outputs, so the record has none, and a dry run writes no
  audit log, so it has no record. What came from the log is shown, not interpreted: names,
  values and errors are code spans, the rest is escaped, and invisible characters are escapes,
  so a step name or an error can't add a heading, a link or a table cell. [A change record](#a-change-record)
  shows one.
- **Both take `--output json`**: `runs` writes one object per run, `runs show` the run with its
  audit lines. A line in an audit log that isn't an audit record, or a log that can't be read,
  is skipped with a warning on stderr, and the rest still list. A half-written line, which is what a crash leaves
  (see [the audit log](../reference/audit-log.md)), is skipped with a warning of its own.

They read the audit logs and state files and nothing else, so they show only what the audit
log holds: parameter values and secret references. An error or value there can hold a remote server's text;
both print its control characters as escapes such as `\x1b`, so it can't move the cursor,
change colours or retitle the terminal. So are the characters that print as nothing or change
how the text around them reads: the zero-width and bidirectional controls such as `\u200b` and
`\u202e`, the other Unicode format characters, and the line and paragraph separators. A manual
step's instruction, a gate's plan and the text of `docs` are printed the same way, so text
copied from a runbook can't hide anything. The zero-width joiner and non-joiner (`\u200d`,
`\u200c`) stay, since emoji sequences and Persian and Indic scripts need them. `--output json` keeps the text exact, and writes those characters as `\uXXXX` escapes, so a line that is printed as it is shows them too ([JSON events](../reference/json-events.md)).

## Watching runs

`runs watch` is the list of `runs` on a full screen that reads the history again while you look.
`runs watch RUN` opens one run at once, by its ID or enough of its start:

```sh
go run ./examples/guide runs watch
go run ./examples/guide runs watch d2e68430
```

An opened run shows what `runs show` shows of it, shorter: the `now` line, its steps, and the
commands for what it waits on or to continue it. The commands are written whole, with the
`--state-dir` and `--config` you gave, so you can copy them. On a short terminal they can be below
the last row: scroll down. A command longer than the screen is scrolled through like the rest;
make the window bigger to copy it. Long values come at the end. Nothing is confirmed, declined or
resumed from the screen. Where answers are kept under their writers' names, a run killed while
waiting says that an answer, if one was given, isn't shown: resume it to go on. It takes the filters of `runs`: `--action`, `--target`, `--result`,
`--fleet`, `--change` and `--limit`.

| Keys | What they do |
|---|---|
| `j`, `k`, or the down and up arrows | Choose a run; in an opened run, scroll. |
| `gg`, `G`, or Home and End | The first and the last. |
| Ctrl-D, Ctrl-U, or Page Down and Page Up | Half a page down and up. |
| `l` or Enter | Open the run. |
| `h` or Esc | Go back to the list. |
| `/`, then `n` and `N` | Find text in what is listed, and go to the next or the previous. It hides nothing and reads nothing from the history. Enter goes, Esc cancels. |
| `r` | Read again now. |
| `q` | Quit. Ctrl-C quits too, also while you type. |
| `?` | List the keys. |

The terminal is given back as it was when you quit, when the tool is stopped by a signal, and
while it is suspended with Ctrl-Z; `fg` brings the screen back. It needs a terminal that can draw
a screen: in a pipe, a CI job or with `TERM=dumb` it is refused with exit code 2, and `runs` and
`runs show` are the way. It isn't available on Windows.

**How often it reads.** The list every 10 seconds, or every minute when the targets file puts the
history in a shared store; an opened run every 10 seconds, until it has ended `ok`. When a read
takes long, the next one waits at least ten times as long as it took. When the store doesn't answer, the
screen keeps the last thing it read, says since when, and tries again after a wait that doubles up
to five minutes.

**What it costs in S3**, counted against a local test server with one run in each log. A log is one
action on one target (and, for some actions, one set of values):

| One refresh of | 10 logs | 200 logs |
|---|---|---|
| an opened run | 6 requests | 6 requests |
| the list | 123 requests, as `runs` | 1,333 requests, as `runs` |

The list's numbers are for runs a minute apart; when the newest record of every log has the same
time, it has to read them all, 2,423 requests on 200 logs. A run that wrote no end costs one request
more, to ask whether it still holds its lock, and when nothing holds it, its log is read once more.
More runs in a log cost more. A list left open on 200 logs makes about 80,000 requests an hour:
open the run you wait for, or narrow the list with `--action` or `--target`.

## A step you fixed by hand

A run stopped at step 4, and you fixed it yourself, from a console or another tool. A plain `--resume`
checks step 4 again, and if its check doesn't see your fix, it applies step 4 again or fails. To say the
step is done and go on from step 5, give the step's name and why:

```sh
guide site release deploy --notice=5 --version=1.4.0 --resume \
  --mark-done upload --reason "CHG-1234 uploaded from the console"
```

`runs show` prints this line for a run whose step failed, and so does the failure message of a `--resume` that
fails again. The run goes on from the next step, and the history says so, apart from a step that ran:

```
  19:41:02  marked-done upload (by hand, by you): CHG-1234 uploaded from the console
```

`runs show --output markdown` says it too, in the table of steps, and the target's webhook says on its start
message that the resume marked the step (`marked_done`, with the `reason`).

What a mark can and can't do:

- **Only the step the run stopped at,** and only one that failed, needs a person's fix, or was in progress when the run was killed. Another step's name is
  refused with the one the run stopped at. `--reason` is required.
- **Not a way round an approval.** A gate, a manual step, a step handed to another person, a parked run and a
  revert can't be marked done: answer the gate or manual step, wait for the park or end it with `--abandon`.
  The steps after a marked one run as usual, and ask as usual.
- **The step sets no output.** A later step that reads one of its outputs fails with a message that says the
  step was marked done by hand; the step that needs the value has to get it another way.
- **A revert leaves it alone.** The run didn't change the step, so `--revert` (and `--undo-on-failure`) don't
  undo it, and each says so: `note: step "upload" was marked done by hand in run 3f9a1c2e, so its undo is not
  run`.
- **A plan's `apply FILE --resume` can mark a step too.** The line in the history carries the plan's ID like
  its other lines. Not with `--targets`: a fleet's runs are marked one target at a time, with `--target`.

## A change record

Change management wants every production change in a ticket, and an incident wants a timeline.
Here is the record of a publish that failed and was resumed:

```markdown
# Change record: notes site publish

| | |
|---|---|
| Action | `notes site publish` |
| Started | 2026-03-02 14:05:12 UTC by `you` |
| Reason | CHG-1234 publish the notes |
| Ended | 2026-03-02 14:19:44 UTC |
| Took | 14m32s from first start to end, 10s of it in its 2 attempts |
| Result | `ok` |
| Run | `d2e68430-5d1e-4a0b-9c7a-3f1b9f6c2a10` |
| Process | `a5d3e85416315390` |

## Attempt 1

2026-03-02 14:05:12 UTC by `you`: CHG-1234 publish the notes

| Time | Step | Result | Took | By |
|---|---|---|---|---|
| 14:05:13 | `create-dir` | done | under 1s |  |
| 14:05:14 | `write-page` | done | 1s |  |
| 14:05:17 | `publish` | failed | 4s |  |
| 14:05:17 | | ended: failed | | |

## Attempt 2, resumed

2026-03-02 14:19:40 UTC by `you`: CHG-1234 publish target is up

| Time | Step | Result | Took | By |
|---|---|---|---|---|
| 14:19:40 | `create-dir` | done in an earlier attempt |  |  |
| 14:19:40 | `write-page` | done in an earlier attempt |  |  |
| 14:19:44 | `publish` | done | 5s |  |
| 14:19:44 | | ended: ok | | |

## Errors

- 14:05:17, `publish`: `publish target unavailable (set DEMO_PUBLISH_OK=1)`

```

## How long a step took last time

A run that is going on a long night answers "is this step slow, and how much longer?" from the
history, with nothing to time by hand. The audit log has when each step ended, so a run is compared
with the last one that ended `ok`:

```console
$ ops --target prod db restore run
timing from the run of 2026-12-10
applied     fetch-backup (1m40s, last time 1m12s)
about 14m left
applied     restore (12m, last time 13m)
about 1m left, not counting questions
confirmed   check-with-owner (3m, last time 2m)
about 1m left
applied     reopen (58s, last time 1m)
```

- **Which run.** The newest run of the same action, on the same target and with the same values, that ended
  `ok`, its resumes counted as one. A revert, a run that failed and a run still going are not compared with. A rehearsal
  is compared with a rehearsal, and any other run with another run: a rehearsal answers every question yes, so its steps are
  shorter for no reason of the process's. With no such run nothing is shown: no estimate, no error. A history that
  can't be read is the same as none.
- **Other values.** When the same values have no earlier run, the newest run of the same action and target made with other values is used,
  from the three logs of other values written last. The text says so: `timing from the run of 2026-12-10, with other values`,
  `last time, with other values 1m12s`, `from a run with other values`, and `last_values` is `other` in JSON. A number from other values
  can be far off (another host, another size), so read it as a guide. This is only
  done where the state is kept on this machine: with [shared state](teams.md#sharing-state-between-machines) only the same values are compared with.
- **A step's time** is from the end of the step before it, to its own end. A step that ran in more than one invocation (it failed, and
  `--resume` tried it again) is the sum of its attempts; the time between a stop and the `--resume` is not in it. A step the
  earlier run skipped as done took no time.
- **Time left** is what the steps still to come took last time, added. A step the earlier run didn't have adds nothing, so it is
  at least that much; it says `about`. A step that asks a person (a manual step, a gate, a step another person confirms) and a wait that
  parks the run are left out, and the line says so, `not counting questions or a parked wait`: how long a person takes is not how long the step takes.
  A step that waits for a job (`waited`) is counted: it is machine time, and what makes a night long.
- **Short things say nothing.** A step that took under a second, in both runs, shows no times, and neither does a step that was skipped as done. When the earlier run took under five seconds in all, nothing is shown.
- **A dry run** runs no step, so it shows one line, `the last run of this took 4m10s (1m05s of it was questions), on 2026-12-10`.
- **`--output json`** has the same numbers as [fields of the events](../reference/json-events.md#the-fields-of-a-run-event): `last_run_at`,
  `last_values`, `last_took` and `last_questions` on `start`, and `took`, `last`, `left` and `left_not_counting` on `step`. They are
  left out when not known.
- **`rehearse`** shows each action's total against its last rehearsal on that target: `ok, 2m10s, last time 1m55s`; its
  JSON has `took` and `last_took`. The undo of a rehearsal is a run of its own and isn't in it.
- **Cost.** A start reads the end of one log, back to the start of the last matching run, and at most the last 5,000 lines of it; after
  the run is accepted, so a run that is refused or finds another running reads nothing. Looking for other values lists the one
  target's folder and reads at most three logs.
- **Left out.** Averages and percentiles over many runs, a target time for a step (see [Measuring a recovery](#measuring-a-recovery)
  for the target time of a whole action) and a trend.

## Measuring a recovery

A recovery drill (restore from a backup, fail over) is judged against a recovery time objective. A
target can say how long an action should take, in the targets file, which is where the owner of the
objective sets it:

```json
{"targets": {"prod": {"recovery_time": {"db restore run": "30m"}}}}
```

A run of `db restore run` on `prod` is then recorded with that `recovery_time` on its start line, so
a drill keeps the objective it was made under even if the file is edited later. The time is
measured from the run's first start to its final end, as `runs` shows them: it includes manual steps,
gates, waits, and the gap between a stop and the `--resume` that continued it, as a real recovery
would have. A run that ended `ok` is judged `within` the time (or exactly on it) or `over` it; one
that failed, parked or hasn't ended shows its time so far and is not judged. A resumed run is judged
by the objective its first start had.

- **`runs`** says it in the RESULT column: `ok in 22m0s (target 30m)`, or `ok in 41m0s (over target 30m)`.
  The result stays `ok`, so `runs --result ok` finds it. A run with no recovery time shows `ok` as before.
- **`runs show`** has a `recovery` line, and `--output markdown` a Recovery row in the change record.
- **`runs --output json`** has `recovery_time` and, for a run that ended ok, `recovery` (`"within"` or `"over"`).
  `elapsed_seconds` is there for every run that started, with a recovery time or without (one whose clock stepped back has
  it only with a recovery time): the seconds from its first start to the last line the run wrote itself, so a run that wrote
  no end counts up to there.
- **When it was last drilled** is the newest `ok` run of the action on the target: `runs --action "db restore run" --target prod`,
  or `last_ok` in `rot --output json`.

To measure a recovery, resume a stopped run rather than starting it again: a new run counts only its
own time. Any `ok` run of a listed action is judged, a real recovery as much as a drill, and so is a
`rehearse` run on a target that lists it (the cheapest drill). A fleet judges each target's run by
that target's own entry, and an `apply` is measured from the apply's start, not from when the plan was
made. An undo is no recovery: a `--revert`, the undo of `--undo-on-failure` and a rehearsal's undo are recorded with no recovery time and are never judged. Recovery point objectives (how much data may be lost) and a schedule for drills are not measured or kept.

## Exporting runs for an audit

An audit asks for the evidence of a period: every change made in the quarter, who ran it, under which
ticket, who confirmed it, how it ended. `runs export` writes one row for each run:

```sh
mytool runs export --since 2026-10-01 --until 2027-01-01 > q4.csv
mytool runs export --since all --change CHG-1234 --output json
```

- **The period.** `--since` is needed, so that a file is never quietly a partial one. A date is
  midnight in your time zone, and `--until` is not included, so `--until 2027-01-01` ends with
  31 December. The window is printed on stderr in UTC, and every time in the file is UTC (RFC 3339).
  A run is in the period when **any record of it** is: a run begun on 30 September, stopped, and resumed
  on 2 October, when the change was made, is in both quarters' files. Its `started` is still its first
  start.
- **The columns** (`--output csv` has a header row and RFC 4180 rows): `run_id`, `action`, `target`,
  `run_by` (everyone who started or resumed it, in order), `started`, `ended` (empty for a run that
  hasn't ended), `result`, `reason`, `change` (every ticket), `standard`, `plan_id`, `planned_by`,
  `approved_by`, `approved_at`, `confirmed_by` (those who confirmed a step, not those who declined one),
  `outside_window`, `recovery_time`, `elapsed_seconds`, `recovery`, `fleet` and `reverts`. Several people
  or tickets in one cell are joined by `; `. A run from before a column was recorded leaves it empty. The
  runs' values are not written: `runs show` has them. `--output json` writes the same fields, one object a
  line, with the lists as lists.
- **A refusal is a row** (`result` `refused`), as is a broken lock (`unlocked`): the history keeps attempts,
  and an auditor may want them.
- **Text in a spreadsheet.** A cell that begins with `=`, `+`, `-` or `@` gets a `'` in front, so that a
  spreadsheet shows a reason or a ticket that looks like a formula as text, and doesn't run it: the ticket
  `-5` reads `'-5` in the file. Invisible and bidirectional characters are written as escapes, as in every
  other output.
- **Order and memory.** It reads one audit log at a time and writes its rows before reading the next, so
  the file is never held whole, and the most it holds is the runs of the busiest one log in the period. The
  rows go log by log, the newest run first within one: sort by `started` in the spreadsheet.
- **A file that isn't whole says so.** A log that can't be read (a permission), or that has a line that isn't
  a record (damage: text that isn't JSON, a record with a wrong field, bytes that aren't valid UTF-8; the run on it could be missing, with its ticket), is named on stderr
  with how many lines were left out, the command exits with code 1, and the rows it could read are still
  written: check the exit code before an audit file is handed over. A half-written line, the front of a record cut short, which is what a crash or
  a full disk leaves, is not damage: the export warns on stderr, naming the file and the line, skips it and exits 0 when
  nothing else is wrong. The run it belonged to may read as unfinished, so look at the warning when a run you expect is not there. `--result` takes one of `ok`, `failed`, `parked`,
  `abandoned`, `unfinished`, `refused`, `unlocked`, `not-undone` or `dry-run` (a dry run is listed only when it made a credential); another word is refused, so a typo isn't an empty file.
- **Not covered:** each step (`runs show`), the values, a PDF, and a signature or checksum of the file
  (`sha256sum` it, and keep the sum with it).

## Sending runs to a central log

A team that keeps its logs in one place (a log system, a SIEM) gets every run from the audit log. The tool sends nothing by itself: the log is a file, or objects in the team's bucket, and there are three ways to get it where the team looks.

**Where the records are.**

- **On a machine:** `<state-dir>/<system>/<resource>/<action>/audit.jsonl`, under `target-<name>/` for a run against a target, and under a folder named by a hash of the values for an action that has parameters. The state directory is `--state-dir`, or `$XDG_STATE_HOME/<tool>` (`~/.local/state/<tool>` when that is unset). One file for each action and target holds every run of it, and a run only ever appends to it.
- **With [shared state](teams.md#sharing-state-between-machines):** objects in the team's bucket, under `<prefix>/<system>/<resource>/<action>/[target-<name>/][<hash of the values>/]audit/yyyy/mm/dd/`, one object for each invocation of a run (a start, a resume), named for a UTC time and the run's ID. The time is when the invocation started, by the writing machine's clock, or just after the run's object before it where that is later, so that a run's objects sort in the order they were written (the folder's day is the UTC day of that time, and the `time` of the lines in it is the writing machine's own). Nothing is written to the machine's own file while the store is on.

**What a line holds.** One JSON object a line, in three kinds: `start`, a step, and `end`. This is the start of a run and its steps, shown by picking four fields (the whole line has more: [the fields](../reference/audit-log.md#the-fields)):

```console
$ jq -c '{time,run_id:.run_id[0:8],run,step,result}' notes/site/publish/target-prod/audit.jsonl
{"time":"2026-12-20T18:37:57.615166+01:00","run_id":"f0413b89","run":"start","step":null,"result":null}
{"time":"2026-12-20T18:37:57.616662+01:00","run_id":"f0413b89","run":null,"step":"create-dir","result":"skipped"}
{"time":"2026-12-20T18:37:57.650618+01:00","run_id":"f0413b89","run":null,"step":"publish","result":"applied"}
{"time":"2026-12-20T18:37:57.661565+01:00","run_id":"f0413b89","run":"end","step":null,"result":"ok"}
```

- **A run is its `run_id`.** Group by it; a resumed run has more than one `start` and `end` under the same ID. `run` says `start` or `end`, `step` and `result` say what a step did, and `user`, `reason` and `change` on the `start` line say who started it and why.
- **`time` is RFC 3339 in the writer's own time zone**, with its offset (`+01:00` above), not in UTC. A log system that reads RFC 3339 puts it on the right instant; give it the field to read as the event time.
- **Secrets are not in it:** a secret shows as its reference and an error is cut as it is on screen. It has no step outputs. [The audit log](../reference/audit-log.md) says the rest.
- **A half line.** A crash can leave the front of a line at the end of a file. The next run starts its first line on a new line, which ends the half line, so a shipper that follows the file sends it then, as one line that is not JSON. Expect one, or test each line with `jq -e .` before sending it (as a filter over the whole stream, jq stops at that line and drops the run's lines after it).

**1. Read the bucket from the log system.** Point the log system's S3 input at the state prefix (or at `<prefix>/<system>/<resource>/<action>/…/audit/`), and give its role `s3:ListBucket` and `s3:GetObject` on the prefix and nothing else. Each object is JSON Lines. The tool writes each invocation's object again, whole, after every line of the run, so an input that reads an object each time it changes reads the earlier lines again: drop a line you have seen (the pair `run_id` and `time`, with `step` or `run`, names one), or read a day's folder once the day is over (a UTC day, the one in the object's name: an invocation that crosses midnight UTC stays in the day it began, and one from a machine whose clock is behind the run's last object is filed by that object's time, which can be a later day than its own). With versioning on, as [the audit setup](teams.md#the-rest-of-the-bucket) asks, every version of an object is kept. This route is the one that doesn't depend on a machine being on. We have not run it against a real bucket or a particular log system.

**2. Follow the local file with a shipper.** Any shipper that tails a JSON Lines file works: give it the files `<state-dir>/**/audit.jsonl`, the format JSON and `time` as the time. What it does is what this does, run here against a receiver on the same machine, with `tail` as the shipper and `curl` sending each line as it is written:

```console
$ tail -n 0 -F "$LOG" | while IFS= read -r line; do
>   printf '%s' "$line" | curl -sS -X POST --data-binary @- http://127.0.0.1:8099/logs
> done &
$ mytool notes site publish --reason "second"
$ # the receiver's log, each line shown with its run, step and result picked: one POST for each line of the run
{"run":"start","step":null,"result":null}
{"run":null,"step":"create-dir","result":"skipped"}
{"run":null,"step":"write-page","result":"skipped"}
{"run":null,"step":"publish","result":"skipped"}
{"run":"end","step":null,"result":"ok"}
```

A shipper keeps its place in each file, so a restart picks up where it was; a new action or target is a new file, so use a pattern, not a list. Every machine that runs the tool needs one, and `runs clean` removes old runs from the file, so a shipper that was off for a while may miss a run that was cleaned meanwhile.

**3. The webhook.** A target's `webhook` gets a message when a run starts and when it ends (and when it waits for another person), at a URL kept as a secret reference. It is not the audit log: it has no steps, but it is sent as the run happens, comes from every machine without a shipper on it, and its `time` is UTC. A receiver that is a log collector's HTTP input keeps these as events:

```json
{"v":1,"event":"start","text":"demo: notes site publish on prod: started by you (change CHG-1234): CHG-1234 publish","tool":"demo","action":"notes site publish","target":"prod","reason":"CHG-1234 publish","change":"CHG-1234","user":"you","time":"2026-12-20T17:37:57Z"}
{"v":1,"event":"end","text":"demo: notes site publish on prod: ok (change CHG-1234): CHG-1234 publish","tool":"demo","action":"notes site publish","target":"prod","reason":"CHG-1234 publish","change":"CHG-1234","user":"you","result":"ok","time":"2026-12-20T17:37:57Z"}
```

A webhook that can't be reached only warns and the run goes on, so a message can be missing from the log: the audit log is the record, and the webhook is how people hear of it. [Schedules and alerts](schedules-and-alerts.md#what-a-person-sees) has the target's `webhook` and the failure case.

**Which one.** The bucket for a team with shared state, which wants the record whole and from no machine in particular; the shipper for machines with their own state directories; the webhook for a channel or a collector that wants the news of a run without its steps. They can be used together, and the audit log is the one that can be checked against.

## Which manual step to automate next

Once a runbook is a process, the audit log knows which steps still wait for a person, how
often they run and how long people take. `<tool> runs report` ranks the manual steps of all
actions by the time spent on them, over the last 30 days unless you say otherwise, so you
automate the one that costs the most first:

```console
$ ops runs report
ACTION             STEP                         RUNS  TOTAL    TYPICAL  LONGEST  CONFIRMED BY
db orders restore  restore-the-latest-snapshot  9     4h20m0s  30m0s    40m0s    ana (5), ben (2), carl (2)
db orders restore  stop-the-writers             9     34m0s    3m40s    5m0s     ana (5), ben (2), carl (2)
db orders restore  confirm-the-row-count        9     18m0s    2m0s     3m0s     carl (9)
db orders restore  page-the-on-call             9     15m0s    1m40s    2m20s    ana (5), ben (2), carl (2)
```

- A step's time is how long after the audit line before it, the previous step's result or the
  run's start, the operator confirmed it. A resumed run starts with a line of its own, so the
  pause between an interruption and the resume isn't counted. A person who leaves the prompt
  open is: the total includes such a wait, and the typical time, the median, doesn't. Rows are
  ranked by total time, then by how often the step was confirmed.
- A row is a step of an action: its runs, how many times it was confirmed, the total, typical
  and longest time, and who confirmed it and how often. A step is in the window when its
  confirmation is: `--since` and `--until` take a date (`2026-10-01`), an RFC 3339 time, or how
  long ago (`30d`, `2w`, `36h`); `--since all` reads the whole history. A start given as how long ago counts back from
  `--until`, so `--until 2026-10-01` alone reports the 30 days before it. `--action`, `--target`
  and `--limit` work as in `runs`.
- Only steps that asked a person count: a manual step confirmed, not one whose `Done` said it
  was done, one that was refused, or a gate. Steps you have automated since stop appearing
  once the window has passed them.
- `--output json` writes one object per step: `action`, `step`, `runs`, `confirmed`,
  `total_seconds`, `typical_seconds`, `longest_seconds`, `users` (each with `user` and `count`),
  `first` and `last`.
- Audit lines record whether a step was a manual step or a gate (`"kind"`). In a log written by an
  old version of zoidberg, a gate is told apart only by `"yes":true`; the others are read as manual steps,
  so a gate you answered at the prompt can be among them. The report says so on stderr, and
  marks those rows `assumed_manual` in JSON. An old log without start lines has no
  line to time its first step from, so that step counts as taking no time.
- The window rests on the clock, as `runs` does: lines written after the clock was set back
  are placed by their time, so a window can miss runs written then; `--since all` finds them.
- It reads the audit logs as `runs` does, from the end of each log, and stops at the first run
  from before the window, so a long history costs only the window.

## Which processes may have rotted

A process nobody has run for months has probably drifted from the systems it touches. `<tool> rot` reads the
history and lists the processes you would hesitate to run tonight, with the reason for each:

```console
$ ops rot
ACTION               LAST OK                WHY
db replica rebuild   never                  never run
site release deploy  2026-09-02 on staging  last succeeded 90 days ago, more than 30 days; only ever succeeded on staging, never on a production target
site cert renew      2026-11-28 on prod-1   the last run failed on prod-2 (run 1a2b3c4d, 2 days ago)
3 of 40 processes may have rotted
```

- **Why a process is listed**, as `reasons` in JSON: `never-run`; `never-succeeded`; `stale`, when its last successful
  run ended longer ago than `--older-than` (30 days when left out); `last-failed`, when the newest run on some target
  failed, or was stopped and never resumed or reverted (a run that is still going isn't); `parked-overdue`, when the newest
  run on some target is [parked](timeouts-and-retries.md#parking-a-run-for-hours-or-days) and was due more than a moment ago
  (a park that isn't due yet is waiting, not rot); `staging-only`; and `changed`,
  when its steps or Version differ from those of its last successful run, so that run no longer proves the process.
- **`staging-only`** needs a target marked `"production": true` in [the targets file](../reference/targets-file.md).
  Nothing is guessed from names. With no target marked, the reason is never given and the report says so. A run on a
  target the file doesn't know, or with no target at all, isn't shown to be on staging, so it blocks the reason.
- **A process another process uses** counts through the runs of the one that uses it, and the report says `via`. The run
  counts as ok when the outer run ended ok, and as failed or stopped only when that is where the outer run stopped.
  A run that fails elsewhere says nothing about it. Reverting the outer run undoes its uses too.
- **A fleet** counts as a run on each target. A revert, a refused run and a dry run aren't runs of the process.
- `--exit-code` exits with 11 when any process is listed, so cron or CI can tell "rotted" from 2, "couldn't report".
  `--action` narrows the report, `--all` lists the healthy processes too, and `--output json` writes one object per
  process (`action`, `reasons`, `runs`, `last_ok` with the newest successful run on each target) and a last `summary` line.
- It reads the whole history once, through the same reading as `runs`, so a long history costs time: `runs clean` keeps
  it short. A log it can't read is warned about on stderr and the summary says the report may be incomplete.
  The history of an action the tool no longer has is left out.

## Removing old runs

Audit logs and state grow with every run. `runs clean` removes old runs, their audit lines and
their state: `--older-than 90d` (or a duration such as `12h`) removes the runs that ended longer
ago than that, and `--keep 50` keeps the newest 50 and removes the rest. Given both, a run goes
only when it is old and not among the newest. `--action` and `--target` pick the runs it looks
at, as for `runs`, and `--keep` counts only those. `--dry-run` lists what would go and changes
nothing. Here, with the two failed deploys above, keeping the newer one:

```console
$ go run ./examples/guide runs clean --keep 1 --dry-run
would remove 0 runs
kept 1 run that --resume can continue; --include-resumable removes them too
$ go run ./examples/guide runs clean --keep 1 --include-resumable
STARTED              ACTION               TARGET  RESULT              RUN
2026-11-22 19:39:20  site release deploy  -       failed at announce  d2e68430
removed 1 run
$ go run ./examples/guide runs
STARTED              ACTION               TARGET  RESULT              USER  RUN       VALUES                  REASON
2026-11-22 19:39:22  site release deploy  -       failed at announce  you   fc2b0a17  notice=5 version=1.3.9  CHG-1230 roll back
```

- **A run `--resume` can continue stays**, and so does its state, unless `--include-resumable`
  is given: above, the 1.4.0 deploy could still be resumed.
- **An action that is running is left alone.** `runs clean` takes the lock a run holds, one run
  directory at a time, and skips a directory whose lock a run holds, with a warning. A run
  started in the moment its directory is being cleaned fails at once with exit code 4, as when
  another run is in progress, and changes nothing; start it again. When `runs clean` is
  scheduled next to scheduled runs, run it when they don't, or have the runs retry on exit
  code 4.
- **The audit log stays whole.** A run only appends to its log, and only while holding its
  lock. `runs clean` holds the same lock while it writes a new log without the removed runs'
  lines and renames it over the old one, so no line a run writes is lost, and a reader sees the
  old log or the new one, never part of each. The new log keeps the old one's owner, group and
  mode, so the runs can go on writing it; a clean that can't give it them (run by another user,
  not root) leaves that log alone. A line that isn't an audit record stays. A directory left with no runs
  is removed.
- **A directory it can't clean** is reported with a warning, the others are still cleaned, and
  `runs clean` exits with code 1. Two cleans at once each leave the other's directories alone,
  as they would a running action's, and between them remove everything.
