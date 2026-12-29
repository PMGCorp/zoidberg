# Targets

Most processes run against more than one environment. A **target** names one, and the tool's
targets file, `~/.config/<tool>/targets.json` (or `$XDG_CONFIG_HOME/<tool>/targets.json`, or
`--config FILE`), says what each one means:

```json
{
  "default": "staging",
  "targets": {
    "staging": {"settings": {"notice": "0"}},
    "prod": {"confirm": true, "settings": {"notice": "30"}}
  }
}
```

- **A target gives parameters their values.** Each key in `settings` or `secrets` gives the
  action's parameter of the same name its value, so `Build` and the steps read it like any
  value, and `docs` already lists what an action needs: its parameters. Hosts, URLs and
  names go in `settings`. Secrets go in `secrets`, as [references](secrets.md#secrets) only, which the
  steps resolve when they need them; a value there that isn't a reference is refused.
- **Every key must name a parameter** of one of the tool's actions, so a misspelled key is
  an error, not a parameter quietly left at its default.
- **A target's values are the target's.** A flag for a parameter the target sets is refused,
  so `--target staging` can't run with prod's host and skip prod's confirmation. Flags give
  the other parameters their values.
- **`"confirm": true`** makes every run against the target ask first, as a gate does, showing
  the target's values and the plan. To show the plan, it runs the steps' read-only checks
  before asking, which resolves the target's secrets and connects. A run that can't ask
  stops at once with exit code 3, before any check; `--yes` answers for it.
- **Each target has its own runs.** State, the lock and `--resume` are kept per target, under
  `target-<name>/`, and the audit log and the JSON start event record the target. Target
  names are lowercase letters, digits and `-`.
- **No target, no change.** Without `--target` and without a default target, or without the
  file, an action runs with its parameters' own values.

`--target` picks a target, and the default one is used without it:

```console
$ go run ./examples/guide site release deploy --version 1.4.0 --dry-run
with notice=0 version=1.4.0
on target staging
would-apply releases-dir
    create directory /tmp/zoidberg-guide/releases
would-apply build
would-apply upload
would-ask   go-live
would-ask   announce
    Post in #releases that 1.4.0 goes live in 0 minutes.
unknown     make-current (step "build" has not set output "dir" yet)
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --dry-run
with notice=30 version=1.4.0
on target prod
would-ask   target prod
    Run against target prod: notice=30
would-apply releases-dir
    create directory /tmp/zoidberg-guide/releases
would-apply build
would-apply upload
would-ask   go-live
would-ask   announce
    Post in #releases that 1.4.0 goes live in 30 minutes.
unknown     make-current (step "build" has not set output "dir" yet)
```

Without a person to ask, prod's run stops before checking anything, and a flag can't change
what a target sets:

```console
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --non-interactive
with notice=30 version=1.4.0
on target prod
failed      target prod
Error: step "target prod": ask: a gate needs confirmation, but this run can't ask (input is not a terminal, or --non-interactive); rerun with --yes to pass gates
exit status 3
$ go run ./examples/guide --target staging site release deploy --version 1.4.0 --notice 30
Error: --notice: target staging sets notice; leave the flag out, or use another target
exit status 2
```

A file with a misspelled key is refused, for every action and for `config show`:

```console
$ go run ./examples/guide --config ~/typo.json --target prod site release deploy --version 1.4.0
Error: ~/typo.json: target prod: notise is not a parameter of any action (did you mean notice?)
exit status 2
```

The checks on settings also refuse one that looks like it holds a credential, such as a URL
with `user:password@`, a connection string with `password=`, `passphrase=`, `pass=`, `token=`,
`secret=`, `api_key=` (also `api-key` and `apikey`) or `authorization=`, or a header written
`Authorization: Bearer ...` or `X-Api-Key: ...`. That check is a guard, not a proof: the rule is that a secret goes in
`secrets`, as a reference.

## Reasons and webhooks

Every action takes `--reason`: why you run it, such as a change ticket, in one line of at most
500 bytes, without control or format characters (a reason with a newline, or with U+202E,
which shows the rest of a line reversed, is refused with exit code 2). The audit log records
it on the start line of each run and each resume, and so do the JSON start event, `runs`,
`runs show` and the target's webhook. Two keys in a target build on it:

```json
{
  "targets": {
    "prod": {"require_reason": true, "webhook": "env:GUIDE_RUN_WEBHOOK", "settings": {"notice": "30"}}
  }
}
```

- **`"require_reason": true`** refuses a run against the target without `--reason`, with exit
  code 2, before anything is checked. A dry run doesn't need one, since it changes nothing; a
  `--resume` does, and records its own.
- **`"require_change": true`** does the same for `--change`, the ID of the change ticket, which is
  recorded apart from the reason so that an auditor can go from a ticket to its runs. A dry run
  that makes a plan needs one, so a plan is never approved without it; `--unlock` and `--abandon`
  record one when given and are never refused for lacking it, since they recover a stuck run.
  `"change_pattern"` is a regular expression the whole ID must match, such as `CHG[0-9]{7}`
  (the tool anchors it, so `CHG[0-9]+` doesn't accept `n/a CHG1`); it checks every ID given.
  An `apply` uses the plan's ticket and refuses a different `--change`; a resume gives its own.
  Whether the ticket is approved is not checked: the webhook only tells, and can't stop a run.
- **`"webhook"`** is a [reference](secrets.md#secrets) to a URL that gets a JSON message when a run
  against the target starts, when it waits for a person, and when it ends. The URL is a secret, since whoever has a chat
  service's webhook URL can post to it, so it must be a reference. The message is the tool's own
  JSON, shown below; for a Slack or Teams channel, add [`webhook_format`](#messages-in-slack-and-teams).

With that target:

```console
$ go run ./examples/guide --target prod site release deploy --version 1.4.0
Error: target prod needs --reason, saying why this run is made, such as --reason "CHG-1234 rotate the keys"
exit status 2
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --yes --reason "CHG-1234 release 1.4.0"
with notice=30 version=1.4.0
on target prod
applied     releases-dir
applied     build
uploaded 1.4.0
applied     upload
confirmed   go-live
failed      announce
Error: step "announce": ask: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
exit status 3
```

The webhook got these two messages (a run that waits for another person to confirm a step sends a third, an `awaiting` message, between them) (your login appears where these show `you`):

```json
{"v":1,"event":"start","text":"guide: site release deploy on prod (notice=30 version=1.4.0): started by you: CHG-1234 release 1.4.0","tool":"guide","action":"site release deploy","target":"prod","values":{"notice":"30","version":"1.4.0"},"reason":"CHG-1234 release 1.4.0","user":"you","time":"2026-11-22T18:39:51Z"}
{"v":1,"event":"end","text":"guide: site release deploy on prod (notice=30 version=1.4.0): needs-person at announce: CHG-1234 release 1.4.0","tool":"guide","action":"site release deploy","target":"prod","values":{"notice":"30","version":"1.4.0"},"reason":"CHG-1234 release 1.4.0","user":"you","result":"needs-person","failed_step":"announce","time":"2026-11-22T18:39:51Z"}
```

- **The events.** `event` says which message it is:
  - `start` when the run starts. A resume sends its own, with `resume` set.
  - `awaiting` when the run begins to wait for another person to confirm a step, so that whoever may can be told. It adds `step` (the step), `who` (who may confirm it) and `command` (what they type).
  - `end` when the run ends, however it ends.
- **The fields of every message:** `v` (1), `event`, `text` (all of it in one line, for a
  person), `tool`, `action`, `target`, `values`, `reason`, `change` when a ticket was given, `standard` for a [standard change](safe-production-changes.md#standard-changes), `user`, `resume` on a resume's
  messages, `marked_done` (the step) on the messages of a resume that [marked a step done by hand](run-history.md#a-step-you-fixed-by-hand), with its `reason`, `outside_window` when the run was started outside the maintenance window, `reverts` (the run a revert undoes) and `time` (UTC).
- **The fields of `end`.** `result` is as the [JSON output's](ci-cron-and-bots.md#running-from-ci-cron-and-bots)
  end event says it (`ok`, `failed`, `needs-person`, `parked`, `interrupted`, ...). Two more tell where a run stopped, so
  that a program matches them and doesn't read `text`:
  - `failed_step` is the step that stopped the run, when one did (`failed`, `needs-person`).
  - `parked_step` and `due` are on a run that parked: the step it waits at, and when it can be resumed with `--resume`, in UTC
    (`2026-03-03T09:00:00Z`), rounded up to the next whole second, so that a resume at `due`
    is never refused as too early.

  A failed run:

  ```json
  {"v":1,"event":"end","text":"guide: site release deploy on prod (version=1.4.0): failed at build","tool":"guide","action":"site release deploy","target":"prod","values":{"version":"1.4.0"},"user":"you","result":"failed","failed_step":"build","time":"2026-03-02T09:00:00Z"}
  ```

  A run that parked:

  ```json
  {"v":1,"event":"end","text":"guide: site release deploy on prod (version=1.4.0): parked at soak until Tue 2026-03-03 09:00 UTC","tool":"guide","action":"site release deploy","target":"prod","values":{"version":"1.4.0"},"user":"you","result":"parked","parked_step":"soak","due":"2026-03-03T09:00:00Z","time":"2026-03-02T09:00:00Z"}
  ```

  A message that doesn't apply leaves its field out: a failed run has no `parked_step`, and a run that ended `ok` has neither.
- **Invisible characters are escapes.** A chat service decodes the JSON and shows the text, so a step
  name or a value with a zero-width space or a right-to-left override in it would read differently there
  than it is. In `text`, `reason`, `user`, `failed_step`, `parked_step`, `step`, `who` and `command` such a character, and a
  control character, is written as an escape, `\u202e` and so on, as the text output of a run shows it. The
  fields a program matches on, `values` and `due` among them, are exact.
- **No secrets:** `values` are the action's parameters, with a target's secrets as their
  references. The run's error is left out, since it can quote what a step printed;
  `failed_step` and `parked_step` say where to look, and `runs show` has the rest.
- **It never fails the run.** The reference is resolved first, which can wait for a password
  manager to be unlocked; then each message is a POST of at most 5 seconds. A 307 or 308 redirect to
  the same host is followed; no other redirect is, since the message would not arrive with it.
  A message that fails, takes longer, can't be sent or is answered with such a redirect leaves a
  warning on stderr that says why, never with the URL, and the run goes on. Ctrl-C or SIGTERM
  while the start message is being sent stops it, and the run, at once, and no end message
  is sent. A run that doesn't start sends none: a dry run, one that finds another run in progress (exit code 4), a new run that finds a parked one (it is refused, exit code 4), or a `--resume` that is refused or comes before the run is due (exit code 12).

### Messages in Slack and Teams

With `"webhook_format": "slack"` or `"teams"` beside `"webhook"`, the URL is a channel's own webhook
in that service, and each message is one the channel shows, with no relay in between:

```json
{
  "targets": {
    "prod": {"webhook": "env:GUIDE_RUN_WEBHOOK", "webhook_format": "slack", "settings": {"notice": "30"}}
  }
}
```

The format is never guessed from the URL, and it needs a `webhook`. Left out, the message is the
JSON above.

**Not yet tried on the real services.** The messages follow Slack's and Microsoft's documentation and
are tested against a local receiver only. Send a harmless run to a channel where a ping would bother
nobody before you rely on it.

**Get the URL in Slack** ([Slack's guide](https://docs.slack.dev/messaging/sending-messages-using-incoming-webhooks)):

1. [Create an app](https://api.slack.com/apps?new_app=1) for your workspace. A workspace on the free
   plan takes [up to 10 apps](https://slack.com/help/articles/115002422943), and yours may ask an
   admin to approve one.
2. In the app's settings open **Incoming Webhooks** and turn **Activate Incoming Webhooks** on.
3. **Add New Webhook to Workspace**, pick the channel, **Authorize**.
4. Copy the URL under **Webhook URLs for Your Workspace** into the secret your reference names.

A webhook made in Slack's Workflow Builder expects a different body and doesn't work here.

**Get the URL in Teams** ([Microsoft's guide](https://support.microsoft.com/en-US/teams/apps-service/create-incoming-webhooks-with-workflows-for-microsoft-teams)):

1. Open the **Workflows** app in Teams and pick the template **Send webhook alerts to a channel**. The
   two others limit who may send, and the tool sends no sign-in.
2. Choose the team and the channel, then **Save**.
3. Copy the webhook URL from the workflow's page into the secret your reference names.

Microsoft's pages don't say whether free or personal Teams has the Workflows app; plan for a work or
school account, where an admin can also turn the app off. The workflow belongs to whoever made it, so
[give it a co-owner](https://learn.microsoft.com/en-us/microsoftteams/platform/webhooks-and-connectors/how-to/add-incoming-webhook).
The Office 365 connectors that used to be Teams' incoming webhooks are retired and aren't supported.

A message says the tool, action and target, what happened and at which step, and then, where there is
one, who may confirm and the command they type, who ran it, the reason, the change ticket and the
values. This is what an `awaiting` message sends to Slack:

```json
{"text":"guide: site release deploy on prod: waiting for a person","blocks":[{"type":"rich_text","elements":[
  {"type":"rich_text_section","elements":[
    {"type":"text","text":"guide: site release deploy on prod","style":{"bold":true}},
    {"type":"text","text":"\nWaiting for a person at go-live","style":{"bold":true}},
    {"type":"text","text":"\nuser release-lead may confirm. They type:"}]},
  {"type":"rich_text_preformatted","elements":[
    {"type":"text","text":"guide runs confirm cbdb2ee6-7aec-4cc6-ac9a-cd61dcbe7ff1 go-live"}]},
  {"type":"rich_text_section","elements":[
    {"type":"text","text":"By: you"},
    {"type":"text","text":"\nReason: CHG-1234 release 1.4.0"},
    {"type":"text","text":"\nValues: notice=30 version=1.4.0"}]}]}]}
```

And to Teams:

```json
{"type":"message","attachments":[{"contentType":"application/vnd.microsoft.card.adaptive","content":{
  "type":"AdaptiveCard","$schema":"http://adaptivecards.io/schemas/adaptive-card.json","version":"1.2","body":[
  {"type":"RichTextBlock","inlines":[{"type":"TextRun","text":"guide: site release deploy on prod","weight":"Bolder"}]},
  {"type":"RichTextBlock","inlines":[{"type":"TextRun","text":"Waiting for a person at go-live","weight":"Bolder"}]},
  {"type":"RichTextBlock","inlines":[{"type":"TextRun","text":"user release-lead may confirm. They type:"}]},
  {"type":"RichTextBlock","inlines":[{"type":"TextRun","text":"guide runs confirm cbdb2ee6-7aec-4cc6-ac9a-cd61dcbe7ff1 go-live","fontType":"Monospace"}]},
  {"type":"RichTextBlock","inlines":[{"type":"TextRun","text":"By: you"}]},
  {"type":"RichTextBlock","inlines":[{"type":"TextRun","text":"Reason: CHG-1234 release 1.4.0"}]},
  {"type":"RichTextBlock","inlines":[{"type":"TextRun","text":"Values: notice=30 version=1.4.0"}]}]}}]}
```

- **What a person or a script wrote can't act in the channel.** A reason, a value, a step name or a
  user goes only into an element that the service shows as it is, so `<!channel>`, `<at>` or
  `[a label](https://example.com)` arrives as those characters. A bare address may still become a link
  to itself. Invisible characters and newlines are written as escapes, such as `\u202e` and `\n`.
- **Slack's notification** is the one line it reads markup in, and it holds only the tool, the action,
  the target and a fixed word or the result. A tool or action named with `*`, `_`, `~` or a backtick
  may show formatted there.
- **Long content is cut** and ends in `… (cut)`, so a message is never too big to send. A command
  too long to show (over 2000 bytes) is left out instead, since a part of one must not be pasted: the
  run's own output has it.
- **A success is a message received,** not necessarily posted: check the workflow's run history if one
  doesn't show up in Teams. Slack takes about one message a second for a channel and Teams four
  requests a second, so a large [fleet](fleets-and-inventories.md) may lose messages, each with a
  warning; none is sent again.
