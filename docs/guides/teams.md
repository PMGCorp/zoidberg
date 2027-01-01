# Working in a team

## Who may change what

A target can say who may change things on it, with `rules`:

```json
{"targets": {"prod": {"rules": {
  "run": [
    {"actions": ["postgres role"], "users": ["alice"], "groups": ["dba"]},
    {"groups": ["ops"]}
  ],
  "approve": {"groups": ["leads"]},
  "override_window": {"users": ["alice"]}
}}}}
```

- **`run`** lists who may run actions. A grant has `users` and `groups` (the operating system's
  names; a person in a listed group counts) and, to limit it to some actions, `actions`: each is
  a command path such as `postgres role`, which covers `postgres role create` and every other
  action below it, whole words only (`postgres roles` is not under `postgres role`). A grant
  with no `actions` covers every action. Without `run` anyone may run; with it, only what a
  grant allows is allowed. It covers a run, `--resume`, `apply`, `--revert` and the undo of
  `--undo-on-failure`, all of which change the target, and it is checked before any step.
- **`approve`** is who may `plan approve` a plan of the target, other than the person who made
  it. `apply` checks it again: a plan whose approver isn't in `approve` now is refused (exit code 9).
- **`override_window`** is who may run outside the target's maintenance window with
  `--outside-window`. Without it anyone may. It matters only when the window is closed.

Reading stays open to everyone: a dry run, `--plan`, `plan show`, `check`, `runs`, `docs` and
`config show` change nothing, and `config show` lists the rules. A target without `rules` lets anyone run and override; anyone but the planner may approve.

A refused person gets exit code 9, and the message names the rule and the user:

```text
$ tool --target prod postgres role create
Error: rules.run of target prod doesn't let carol run postgres role create: it allows user alice and group dba; group ops
exit 9
```

The refusal is written to the action's audit log first, with no run, lock or state: who tried
what, which rule stopped them and why, as a line with `"run":"refused"`. `runs` lists it with the
result `refused`. A refused `plan approve` is recorded in the audit log of the plan's action, in the
target's directory. The target's webhook isn't sent, as for any run that doesn't start.

The file is checked when it is read. A rule that can't mean what it says is an error, with exit
code 2: an empty `run` list (nobody could run anything), a grant or `approve` with no user or
group, a name with a `*`, a comma or surrounding spaces, an unknown member, or an action no action
starts with (a typo would otherwise grant nothing, quietly). A user or group the machine doesn't
know is a **warning**, not an error, because a targets file is often shared by machines with
different people: `config show` prints it, and so does a refusal. A typo in a name then shows up
where it locks someone out.

Rules apply to a run against a target, as `require_plan`, `require_reason` and `windows` do. A run
without `--target` (and with no default target) isn't covered by any target's rules, whatever flags
or environment variables it is given instead, such as a connection string in `PGOPS_DSN`. So give
operators targets, not raw connection strings, and keep the production credentials behind the
target's secret references (a [Vault](secrets.md#secrets-in-vault) path whose policy only the right people
can read), so that the rules and the credentials say the same thing.

**What this is, and isn't.** The names come from the operating system and the targets file is a
file on the machine, so this is a guard rail and an audit on machines the team trusts, like
approved plans: it stops mistakes and leaves a record of who tried. It isn't access control.
`runs clean` isn't held to the rules and removes audit logs, the refusals in them included. Anyone who can edit the targets file, or run the tool as another user, or run the steps' commands
themselves, is not stopped.

**Linux builds without cgo.** Names and groups are read with Go's `os/user`. A tool built with
`CGO_ENABLED=0` on Linux reads only `/etc/passwd` and `/etc/group`, so:

- Groups that come from a directory service (LDAP, SSSD) aren't seen: a grant by group refuses
  those people, and `approve` and `override_window` too.
- When the user's uid isn't in `/etc/passwd`, the name falls back to `$USER`, which anyone can set,
  so on such a machine the name is whatever the person says it is.

macOS is not affected: Go reads its accounts and groups without cgo. The release setup that
`zoidberg init` writes (`.goreleaser.yaml`) builds the tool for Linux and macOS with
`CGO_ENABLED=0`, so a Linux release has these limits. A team whose Linux users come from a directory
service should either grant by user name (a name in `users` needs no group lookup), or build the
Linux tool with cgo: remove `CGO_ENABLED=0` from the Linux build, build each architecture on a
machine of its own, and expect the binary to depend on that machine's C library. Either way the
name is the operating system's word, and the check a guard rail. Real access control is the systems' own credentials: the database's
roles, the cloud's policies, and a [Vault](secrets.md#secrets-in-vault) policy per path, which decide what
a person can actually reach.

## Keeping builds up to date

Each team builds its own tool, so an engineer can run a build from months ago against production.
A target can say how old a build may be:

```json
{"targets": {"prod": {"min_build": "v1.4.0", "settings": {"host": "db.prod"}}}}
```

A run that changes `prod` by an older build stops before any step, with exit code 13:

```text
pgops is build v1.3.9, which is older; target prod needs build v1.4.0 or later (min_build in the targets file): update the tool (install the latest release, or rebuild it from the current source) and run it again
```

- **What is compared.** `pgops --version` against `min_build`, as semantic versions. A release gets
  its version from `cli.Version`, which `zoidberg release-setup` sets from the release tag. Without
  it, Go stamps the build with the commit it was made from (`go build` in a clean checkout, or
  `go install` of a commit), such as `v1.4.1-0.20261216123456-abcdef123456`. That counts as newer
  than `v1.4.0` and older than `v1.4.1`; a release candidate is older than its release.
- **Some builds are refused.** A build with local changes can't show it is the code its version
  names: Go adds `+dirty` for any change in the checkout, an untracked file included. A build with
  no version at all (`go run`, `-buildvcs=false`, or a copy of the source without `.git`) can't show
  it is new enough. Neither can change a target with `min_build`. Build from a clean checkout, or
  install a release. There is no flag that lets one through. Targets without `min_build` are not
  affected.
- **What is held to it.** A run, `--resume`, `--revert`, `apply` and each target of a fleet. A dry run,
  `--plan`, `check` and the commands that only read are not, so an old build can still show what it
  would do. `rules explain` says whether this build is new enough. An old build that finishes a newer
  build's failed run leaves that run's
  [did-not-finish note](../concepts.md#locking-what-an-action-changes) in place, until a run of the
  action with the same target and values ends ok.
- **It is in the targets file.** Whoever can pass `--config` another file can take it out; it keeps
  an honest mistake from reaching production, and doesn't stop someone who works around it. See
  [limitations](../reference/limitations.md).

A `--resume` by another build than the one that started the run prints a warning naming both, and
records them on the `start` line of the [audit log](../reference/audit-log.md). It doesn't refuse: with the same steps and
`Version` the author says the process is the same, and a release should not strand a run that is parked
for days. When a step's code changes in a way that makes completed steps wrong, change `Version`
and the resume is refused, as before (`--allow-changed` goes through).

## A policy engineers can't edit

The rules above are in the targets file on each machine, so `--config` with another file loosens them. A team that
[keeps its state in a bucket](#sharing-state-between-machines) can build the tool so the rules come from the bucket,
in a place engineers can read and not write.

```text
engineer's laptop                           shared bucket (acme-ops-state)
  targets.json   settings, secrets    ->    pgops/          state, locks, history   (engineers write)
  the tool       (built by the team)  ->    pgops-policy/   policy.json             (engineers only read)
```

The address is in the build, next to `Version`, in your `main`, so no file an engineer edits can change it. It names
the policy and the state, each as the `state` member of the targets file does:

```text
cli.SharedPolicy = &cli.PolicyLocation{
	State:  `{"s3": {"bucket": "acme-ops-state", "prefix": "pgops"}}`,
	Policy: `{"s3": {"bucket": "acme-ops-state", "prefix": "pgops-policy"}}`,
}
```

`policy.json` has the guarding members of each target, and nothing else:

```json
{"closed": true,
 "targets": {
   "prod":    {"require_plan": true, "require_reason": true, "min_build": "v1.4.0",
               "windows": [{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}],
               "rules": {"run": ["group:ops"], "approve": ["group:dba"]}},
   "staging": {},
   "dev":     {}}}
```

- **What comes from it.** `production`, `confirm`, `require_reason`, `require_change`, `change_pattern`,
  `require_plan`, `min_build`, `standard`, `recovery_time`, `plan_expires_after`, `windows`, `rules`, `webhook` and `webhook_format`.
  The file keeps `default`, `settings`, `secrets`, `inventories` and `state`: where a run goes and how it logs in, not
  whether it may run. Settings or secrets in the policy, and members it doesn't know, make it an error.
- **Which wins.** For a target the policy lists (and the machine has, in its file or an inventory) the policy's value
  replaces the file's. A value in the file that differs is ignored, and `config show` and `rules explain` say so.
- **`closed`.** With `"closed": true` every target must be listed: an unlisted target, or a run with no `--target`, is
  refused. Without it a target the policy doesn't list is the file's own, as before, so a new name is not guarded.
- **The state is pinned too.** A run that changes a governed target must keep its state in the store `State` names
  (the same bucket and prefix). Another bucket or prefix, no `state` member, or `--state-dir` is refused. The file's
  `endpoint` is not used for that store.
- **When the policy can't be read.** A run that changes something, `--resume`, `--revert` and `apply` are refused with
  exit code [14](../reference/exit-codes.md) (`policy`): a guard you can drop by unplugging the network isn't a guard.
  A dry run, `--plan`, `check`, `rules explain` and `config show` still work from the file, with a line saying the
  policy was not read. Nothing is cached on disk, as a copy would be a file an engineer can edit.
- **Which policy ran.** The `start` line of each run records `policy`: the object's version ID and a short hash.
- **A policy that is too big, or the bucket that isn't there.** An object over 1 MiB is refused as "not a policy",
  with exit code 14, without being read whole. The policy's refusals are decided before the state is opened, so with
  the bucket down or wrong a run (and each target of a fleet) is still refused for the policy with 14 when the policy is what's wrong (it can't be
  read, or the run's state isn't the team's). When the policy is fine and the target isn't governed, a store that
  can't be opened is the store's error, exit code 2.
- **A policy that names an action this build doesn't have** is not an error: that entry can't apply to the build, so
  it is skipped. One policy is shared by every build in use.

### Moving to a shared policy

A team that runs the tool today has its rules in a targets file on each machine. Moving them doesn't need writing
the policy by hand, and doesn't need to lock anyone out on the day:

1. **Export.** `pgops policy export` prints the policy the targets file already means: for each target (the file's and
   its inventories'), the guarding members, in the shape the tool reads. Settings, secrets, the default target, state
   and inventories stay out, and so does a target with no guard members. `--closed` adds `"closed": true`. Nothing is
   written anywhere: the person who keeps the policy reviews the output and uploads it as `policy.json`.
2. **Compare.** `pgops policy diff` says, for each target and member, what the file has and what the policy has. It
   only reads, so a CI job can run it: the exit code is 0 when nothing differs, 5 when something does, 14 when the
   policy can't be read. Run it on each machine's file, since each may differ. With a closed policy a target the policy
   doesn't list is a difference (a run against it would be refused); a target only the policy has is said, and is not
   one.
3. **Observe.** Build the tool with `Observe: true` in `cli.PolicyLocation`. It reads the policy and uses the targets
   file as before, nothing is governed or refused, and each run, `check`, `rules explain` and `config show` say where
   the policy differs ("target prod: require_reason: the targets file has nothing, the shared policy has true"). An
   unreadable policy is a note too. `Observe` is in the build, like the address, so a targets file can't set it. The
   audit line's `policy` says `observed <version>`. Observe also says when a machine keeps its state anywhere but the
   team's store (another bucket or prefix, no `state` member, or `--state-dir`), which enforcing would refuse, and
   `policy diff` counts that as a difference.
4. **Enforce.** Build without `Observe`. From then on the policy wins, as described above.

Run `policy diff` again after the policy changes; a file that keeps rules the policy now holds is ignored, and
`config show` names which.

### Recording who ran it

The audit's `user` is the machine's login name, which whoever can change it can set. A team on S3 can add `"identity": "sts"` to the policy:

```text
{"identity": "sts", "targets": {"prod": {}}}
```

The tool then asks AWS who the credentials of the team's store are (STS `GetCallerIdentity`, which needs no permission) and writes `identity` (the ARN), `userid` and `account` on each `start` line and each answer, beside `user`. `pgops policy identity` prints the three, with or without the member in the policy, so whoever keeps the policy can see what a run would record. Under `Observe` the lookup is made and recorded and nothing is refused.

- **What it is.** What the tool saw: a record, with CloudTrail as the proof. No rule uses it yet; a rule that did would be decided on the live answer, not on a line in the bucket that anyone with `PutObject` could write.
- **Where it asks.** The regional STS address of the store's region. `AWS_ENDPOINT_URL_STS`, `AWS_ENDPOINT_URL`, a profile's `endpoint_url` and `AWS_CA_BUNDLE` are not read for it. A team that needs another address (a VPC endpoint) names it in the policy with `"sts_endpoint"`, which must be an `https` address; anything else makes the policy not a policy (exit 14).
- **When AWS can't say.** A run that changes something of a target the policy governs gives exit 14, as an unreadable policy does. A dry run, `check` and `rules explain` go on and say so. A target the policy doesn't govern is told, and runs.
- **One person, two roles** are two principals. See [limitations](../reference/limitations.md).

### Deciding by who AWS says it is

With `principals` in the policy, the rules of the targets it governs are about the identity AWS gave, and not about login names or the machine's groups:

```text
{"identity": "sts",
 "principals": {"ops":   ["AROAEXAMPLE:*"],
                "leads": ["AIDAEXAMPLE", "AROAPINNED:carol@acme.example"]},
 "pinned_roles": ["AROAPINNED"],
 "targets": {"prod": {"rules": {"run": [{"groups": ["ops", "leads"]}],
                                "override_window": {"groups": ["leads"]}}}}}
```

`pgops policy identity` prints the `userid` to copy.

- **What a pattern is.** `principals` maps a group name to patterns on the `userid`: for a role session the role's own ID, a colon and the session name. The role's ID is assigned by AWS and nobody can retype it, so it is written out (capital letters and digits). A `*` stands for any run of characters that has no `:` and no `/`; the whole `userid` must match, capitals and lower case are different, and there are no regular expressions. `AROAEXAMPLE:*` does not match another role's ID, or a longer one that starts the same.
- **Sessions.** Whoever assumes a role names the session (`aws sts assume-role --role-session-name alice`), unless the role's trust policy fixes it, as AWS SSO's does. So a pattern may name a session only of a role listed in `pinned_roles`; for any other role it is `ROLE:*`, and every session of the role is in. Otherwise the policy is not a policy (exit 14).
- **In the rules.** `groups` are names in `principals`; `users` are patterns of the same kind, and a login name is refused. The machine's groups and the groups a line says are never used. A person AWS can't identify is in no group: the rule refuses them, and a run that changes something is refused with 14 anyway.
- **What it covers so far.** `rules.run`, `rules.override_window`, `rules.confirm` and `rules.approve` (with `require_plan`) of the targets the policy governs. A target the policy doesn't govern keeps the targets file's rules, by login name.
- **Confirming a step.** A step that `rules.confirm` hands to someone else is answered under the answerer's own key in the team's store: `<prefix>/answers/<userid>/<run id>/<step>/<ask>.json`. The run reads who answered from that key, and never from what the object says, and `runs confirm` writes only under the key of the identity AWS gives the person who runs it. The run puts a random `ask` on its awaiting line and accepts only an answer with it, so an old answer or a replay is none. `--resume` finds an answer given while the run was stopped. This needs the team's s3 store: a target the policy governs can't use `--state-dir`, and the policy check refuses the run with 14. The audit log has no answer line for such a step; the run's own `confirmed` line names the writer.
- **The bucket must say it.** What is under `answers/<userid>/` was written by that person only if the bucket stops everyone else writing or deleting there. IAM can't say "everything under the prefix but `answers/`" in an Allow, so the Deny names what the team role may still change: each system's folder, `audit`, and its own answers. Add this to the team role's policy; an explicit Deny beats the Allow above, and anything you forgot to list is refused, so name every system (`db` here stands for one):

```text
{
  "Sid": "AnswersOnlyUnderYourOwnName",
  "Effect": "Deny",
  "Action": ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion",
             "s3:PutObjectRetention", "s3:PutObjectLegalHold",
             "s3:BypassGovernanceRetention"],
  "NotResource": ["arn:aws:s3:::acme-ops-state/pgops/answers/${aws:userid}/*",
                  "arn:aws:s3:::acme-ops-state/pgops/audit/*",
                  "arn:aws:s3:::acme-ops-state/pgops/db/*"]
}
```

  `${aws:userid}` is the same identifier as the `userid` the tool records. **We have not tried this policy on real AWS**: the variable's form for role sessions is as AWS documents it, but test it with two roles in a scratch bucket before you rely on it. Without the Deny, anyone who may write the prefix can write an answer under another's name, and the run would believe it. The run's own awaiting line, which says who runs it, is still only its writer's word; CloudTrail is the check. The name `answers` at the root of the state prefix is taken: a system called `answers` would collide with it.
- **Approving a plan.** The plan file says who made and approved it only by its writer's word, so under `principals` the store does: `--plan` keeps `plans/<digest>/made.json` under the planner's own key, `plan approve` keeps `approved.json` under the approver's, and `apply` reads both, from the store. It runs only if someone `rules.approve` allows (anyone, where it isn't set) approved it, and none of the people who made it is that someone (two sessions of one role are one person). A plan whose `made.json` or `approved.json` isn't in the store, such as one made or approved before this release, is refused with 8: make it again, or approve it again. The same bucket policy covers these keys. Anyone who can write a `made.json` for a plan's digest under their own key becomes a maker of it, and blocks their own role from approving it: that can hold a plan up, never approve one.
- **Checking the bucket.** `pgops policy identity --check` writes, and then deletes, an object under another principal's key, and expects the store to refuse both. If either goes through it removes what it wrote, says so, and exits 1: the bucket policy above isn't doing its job. It has not been run against real AWS by us.
- **Another person.** Where a rule wants another person, two sessions of a role anyone may assume are one person, and two roles are two, even when one human holds both. Only a pinned role's sessions are told apart.
- **Moving to it.** Under `Observe` the targets file's rules decide as before, and a run says where the policy's rules would decide differently; `policy diff` says that the policy's rules are about the identity. `rules explain` answers for who you are now, and can't be asked about another user (`--user`) for such a target.

### Making it read-only

Give engineers `s3:GetObject` on the policy prefix, and deny everyone but one role every other action there, even if
their role has broad rights elsewhere. Denying by `NotAction` also stops them deleting the newest version of the
policy, which would bring back an older, looser one:

```json
{"Version": "2012-10-17", "Statement": [
 {"Effect": "Allow", "Action": ["s3:GetObject", "s3:GetObjectVersion"], "Resource": "arn:aws:s3:::acme-ops-state/pgops-policy/*"},
 {"Effect": "Deny",  "NotAction": ["s3:GetObject", "s3:GetObjectVersion"],
  "Resource": "arn:aws:s3:::acme-ops-state/pgops-policy/*",
  "Condition": {"StringNotEquals": {"aws:PrincipalArn": "arn:aws:iam::123456789012:role/pgops-policy-admin"}}}]}
```

The tool needs no more than `GetObject` there (and `GetObjectVersion` if you read an earlier version by hand). Let the `pgops-policy-admin` role be a CI job that applies a reviewed
pull request, so a change has two people on it, turn on bucket versioning so old versions can't be quietly replaced,
and CloudTrail data events for the prefix.

### The rest of the bucket

The policy prefix is the part engineers only read. The rest of the setup is what keeps the audit and the state from
being rewritten by the people they record:

- **A prefix for each.** Keep the policy, the state (and its audit) under prefixes of their own, and not one inside
  the other: `pgops-policy/` and `pgops/` above, not `pgops/policy/`. The team role's policy above names `pgops/*` and
  nothing near `pgops-policy/`.
- **Audit lines kept.** The audit lines are objects under `<state prefix>/…/audit/…`, and the tool writes each one again, whole, after every line of a run. Turn on
  S3 Object Lock for the bucket (versioning comes with it) with a default retention, in compliance mode if you want
  nobody to be able to shorten a version, or governance mode and keep `s3:BypassGovernanceRetention` away from the team's
  role. Then deny engineers `s3:DeleteObject`, `s3:DeleteObjectVersion`, `s3:PutObjectRetention` and
  `s3:BypassGovernanceRetention` on `arn:aws:s3:::acme-ops-state/pgops/*/audit/*` (a wildcard matches slashes), and
  leave them `s3:PutObject` there, which the tool needs to add a line. That is also what lets anyone with it replace the
  current object; nothing here stops that, and no deny for it has been tried. Every version is kept and locked, so the
  earlier versions and CloudTrail show what was there. The locks and `state.json` keep the delete and
  overwrite rights the tool uses for them, so the deny is on the `audit/` keys only.
- **Versioning and CloudTrail.** Versioning on the whole bucket, so an overwritten or deleted object has its earlier
  version; CloudTrail data events on the bucket, so who did what to it is recorded where the team's role can't reach.
- **Read the policy with its own role or the team's.** If the policy and the state share a bucket, the team's role is
  the one policy above plus `s3:GetObject` on `pgops-policy/*`; the Deny keeps it from anything else there.

This setup has not been run against a real AWS account by the people who wrote it; test it in a scratch bucket before
you rely on it, with an engineer's role: try to overwrite the policy, to delete an audit line, and to delete a version.

### What it does not stop

It stops `--config` and edits of the file; it does not stop someone who builds their own tool, or points
`AWS_ENDPOINT_URL` or `AWS_PROFILE` at a server they run. Open mode leaves a new target name unguarded. Whoever holds
the policy-admin role changes the rules, and every engineer can read them. The real wall for the rest is credentials
that only a CI role holds. See [limitations](../reference/limitations.md).

A laptop that has these rights can still do this much: read the policy and every object under the state prefix,
including `state.json`, which holds the outputs of the steps of a run that is still active; write and delete locks and
`state.json` under the state prefix (so it can break a lock, or change what a `--resume` continues); and add audit
lines. It can't change the policy, or delete a version of an audit line, with the setup above. It can write a new
version over an audit line, since it needs `s3:PutObject` there to add one: the earlier versions stay, locked, and
CloudTrail shows the write, but `runs` and anyone reading the current object see the new one, so read the audit
with versions in mind when it matters. It can still run a tool it built itself, one built without the policy, or one
pointed at another endpoint.

## Asking before you try

`<tool> rules explain` says what the rules and settings of a target say, without running anything:

```text
$ tool --target prod rules explain postgres role create
postgres role create on target prod, for carol (groups ops)
who may run it: user alice and group dba; group ops
  ok       run              rules.run of target prod lets carol run postgres role create: it allows user alice and group dba; group ops
  needs    window           target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin); the next one opens Mon 2026-03-02 22:00 CET; to run now anyway, give --outside-window and --reason
  ok       override_window  anyone may run outside the window, giving --outside-window and --reason
  needs    reason           target prod needs --reason, saying why this run is made, such as --reason "CHG-1234 rotate the keys"
verdict: may run it now, giving --outside-window and --reason
```

The words are the refusals' own. A run and its explanation are made by the same code, which lists what keeps a run from
starting in the order a run meets it: the explanation lists every stop, where a run tells you the first. Each line says
`ok`, `needs` (something you can add: `--reason`, or `--outside-window` and `--reason` where you may), `stops` (you may
not, or it needs another person: a plan) or `note` (something to know that doesn't decide, such as who may approve a plan and the
steps that `rules.confirm` hands to someone else, and to whom). The verdict is the rules': a run may still stop for a missing
value, a lock another run holds, the state of a plan or a store that doesn't answer; a resume and a revert are held to the same
rules, and an `apply` to the `approve` line instead of `require_plan`.

- **The action** is a command path, or a system or resource for all the actions under it; with none, every action, a line each,
  so a change to a targets file can be read as a table in a pull request.
- **The target** is `--target`, or the file's default. `--targets 'prod-*,staging'` takes the names and patterns a fleet run
  does (`'*'` is all of them), including the targets an inventory lists; targets whose answers are the same are one line, so an
  inventory of hundreds isn't hundreds of lines (`--output json` names them all).
- **Another person:** `--user bob` asks as bob, with the groups this machine finds for them. A user the machine doesn't know is
  said plainly: a rule that names the user is decided, one that names only groups is **can't tell**, never a guess, and
  `--groups dba,ops` says what groups they are in (only with `--user`).
- **A script** can ask: the exit code is 0 whenever it answers. With `--exit-code`, for one action on one target it is the code a
  run would give at its first stop: 9 not allowed, 8 a plan is needed, 7 the window is closed, 2 a reason is needed; for more
  than one, 9 when any is stopped by who is asking, then 6 when any can't be told, else 0.
- `--output json` is one JSON object per answer, with the checks, the verdict and the exit code.

`rules` is a command of its own, so a system can't be called `rules`.

## Sharing state between machines

By default each machine keeps its own state, locks and history (`--state-dir`). A team that runs
the same tool from several machines can keep them in one S3 bucket instead (AWS S3, or a
server that speaks its API, such as MinIO or Cloudflare R2). Then, across machines:

- the lock is shared: two people can't run the same action with the same values against the same
  target at once, nor two runs that [lock the same thing](../concepts.md#locking-what-an-action-changes),
  whatever their values or actions;
- `runs`, `runs show`, `runs report` and the change records show everyone's runs, and a run
  that someone started can be continued with `--resume` by someone else, recorded as theirs;
- an approved plan is applied once whichever machine applies it, and `--revert` sees a later run
  from any machine that changed what it would undo, and [asks](rollback.md) about one with other values that
  touched the same thing.

### Turn it on

The store is opt-in, so that tools that don't use it don't carry the AWS SDK: add
`import _ "github.com/PMGCorp/zoidberg/s3store"` to the tool's main package, for its effect only.

The team's targets file says where the bucket is. It is shared with the team already, so keep
it in the repository; it holds no credential.

```json
{
  "state": {
    "s3": {
      "bucket": "acme-ops-state",
      "prefix": "pgops",
      "region": "eu-west-1"
    }
  },
  "targets": {"prod": {"require_reason": true}}
}
```

The settings are listed in [The targets file](../reference/targets-file.md#the-s3-state): `bucket` (required),
`prefix`, `region`, `endpoint` and `path_style`.

Credentials come from the AWS SDK's own chain on each machine: `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` in the environment, a profile (`AWS_PROFILE`), SSO, or an instance or
task role. They can't be in the targets file, and a setting that isn't one of those is refused.
`--state-dir`, when given, means a directory again, whatever the file says, and the tool warns
on stderr that it is not using the team's history; without a `state` section nothing changes. A tool built without the store that finds `state.s3` in its file says so
and doesn't run, rather than keep a separate history without telling anyone. A targets file that
can't be read at all stops `runs`, `runs clean`, `runs report`, `check` and the actions for the
same reason.

### The bucket

Make it private, with Block Public Access on and default encryption (SSE-S3, or SSE-KMS with a
key your team's role may use). Give the team's role a policy for the prefix and nothing else:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"],
      "Resource": "arn:aws:s3:::acme-ops-state/pgops/*"
    },
    {
      "Effect": "Allow",
      "Action": "s3:ListBucket",
      "Resource": "arn:aws:s3:::acme-ops-state",
      "Condition": {"StringLike": {"s3:prefix": ["pgops/*", "pgops"]}}
    }
  ]
}
```

The tool checks, when it first needs the store, that it can list the prefix, which needs `s3:ListBucket`. The
locks use conditional writes (`If-None-Match` and `If-Match` on a `PutObject`, and `If-Match` on
a `DeleteObject`), which need no permission beyond these.

**What is stored there**, under `<prefix>/<system>/<resource>/<action>/[target-<name>/…]/`:

- `lock`: who holds the lock (their login name and host name, from the machine they run on),
  since when, and a counter the holder bumps as it renews.
- `state.json`: a line naming the lease that wrote it, then the run's state, which is what
  `--resume` continues. **It holds the saved outputs of the steps that have run**, unredacted,
  exactly as the local `state.json` does, until the run finishes (a finished run's outputs are
  removed). A step that passes a value to a later step with an output puts that value in the
  bucket. Keep secrets out of [outputs](parameters-and-data.md#passing-data-between-steps), and keep the bucket
  private and encrypted: whoever can read the prefix can read them.
- `audit/yyyy/mm/dd/…jsonl`: the audit lines, one object for each time a run was started,
  resumed, or refused. A run's objects are named in the order they were written, so the time in
  a name can be later than the writing machine's clock said. The lines are the redacted text the local audit log holds, nothing more:
  secret references, never the values, and an error with a secret's text in it is cut as it is
  locally.

Nothing is copied from a machine's local history, and nothing writes to it while the store is
on. The runs already in a state directory stay where they are; `--state-dir` shows them. Finish
what is running before you switch, so nothing is half done in a place the team can't see.

### How the lock works, and what it doesn't promise

The lock is a lease on the `lock` object, made with a conditional write that only one of any
number of runs can win. Its holder renews it every 30 seconds. With the defaults:

- A holder that has not **renewed for a minute stops**: its run ends with exit code 4 and
  "the lock was lost", the step in progress is cancelled, no state it writes after that lands (its
  audit lines still do, so the history says what it was doing), and `--undo-on-failure` does not run. `--resume` continues the run.
- Another run may **take the lock over** only when it is more than **two and a half minutes**
  old, by the bucket server's own clock (not the clocks of the machines, which may be wrong
  by any amount). So a holder has stopped at least a minute and a half before anyone else
  starts.
- A holder that was only slow, or whose laptop slept, and wakes up after another run took the
  lock, finds that its writes are refused: the state is written only on the version the holder
  last saw, and whoever takes a lock writes the state again under its own name first. A laptop
  that sleeps for more than the minute ends its run, as a holder that lost its network does.

**When the store stops answering**, a run ends a few seconds after it has to: the lock is lost
after a minute without a renewal, as above; the history lines still to be written, and the release of the lock, then
share three seconds, not a minute each, and the tool says on stderr which lines couldn't be
written (`runs` then lists the run as `unfinished`, or `failed` without its end); Ctrl-C ends
the tool within about three seconds whatever the store does, writing what it can in that time.
That holds for a tool that gets the signal: one started with SIGINT ignored, as a shell does
for a background job (`tool &`) and `nohup` does for hangups, ignores Ctrl-C and ends as it
would without it. A store that
accepts the connection and never answers is said at the first request: "the store didn't answer
within 30s". One that stops answering while a lock is being taken ends the run after half the lock's
lifetime (1 minute with the defaults), with "the store didn't answer", and in a fleet stops the rollout.
Every other request is given up after a minute in which nothing is sent or received; a transfer that
keeps moving is not cut off. The answer to an upload is waited for longer, since its end can't be seen
moving: a minute, and the time the upload (up to 2 MiB of it) takes at 4 KiB a second.

**What is not promised.** A step that doesn't watch its context (a Go step written without
one) goes on running after its run has been told to stop, until it returns; the shell, HTTP
and SQL steps stop. A process a step started that outlives it keeps running. The one-minute
margin is measured by the holder's own clocks, so a holder that is frozen without its clocks
(some virtual machine pauses) learns it has lost the lock when it is running again, not
before, and the state write that follows is refused. Servers other than AWS differ in how they
treat conditional writes: this tool was tested against versitygw, which answers them as AWS
documents; AWS itself, Cloudflare R2 and MinIO have not been tried. If one of them ignored
`If-Match` on a delete, a lock that was let go would wait out the lease instead of freeing
at once; if one ignored it on a write, the lock would not hold. Try your own server with two
machines before you rely on it.

### Breaking a lock

A run that crashed leaves its lock until the lease runs out (two and a half minutes), and
that is usually all there is to do. When you know the holder is gone and can't wait,
`--unlock` on the action breaks the lock now: give the action's command with the same target
and values, and `--unlock --reason "CHG-1240 the deploy host was rebuilt"`. It says
`unlocked <action> on <target>: it was held by <who>, since <time>`.

It needs `--reason`, starts no run, is checked by the target's `rules` as a run of that action
is (see [Who may change what](#who-may-change-what)), and is written to the history as a run
of its own with the result `unlocked`, so `runs` shows who broke whose lock and why. The
holder, if it wasn't dead, is cut off at once: its next write is refused and its run ends as
above. A holder that renews its lock while it is being broken doesn't get in the way. A lock
that another run has taken by then is left, and the message says who holds it. An `--unlock`
that fails after it has cut the holder off says so, and the history records it; give the command
again. A directory that nobody has locked says so and writes nothing. A local state directory
has no lock to break and says that.

A run holds what its action [locks](../concepts.md#locking-what-an-action-changes) with leases of
their own. `--unlock` breaks those too, each only when it is recorded as held by a run of this
action, target and values, and says `; unlocked database on prod too`. A thing that another action
holds is left alone, with who holds it and the `--unlock` command that would break it. So a person
refused for a lock of a run that is gone gives the command of **that** run, which the refusal
prints, not of their own.

### History, cleaning and cost

Each thing a run locks costs about eight requests, and one renewal every 30 seconds while the run
lasts; a run that is refused costs a few. A tool that locks nothing makes no more requests than
before. A thing keeps no history, so `runs` never lists one, and each leaves a small object of
state behind in the bucket, as each action does.

`runs` reads the newest day's objects first and stops when it has enough, so it stays quick on a
long history, which `--limit 0` of course reads in full. `runs clean` works as it does locally,
through the store, one action at a time under its lock. A bucket **lifecycle rule** can expire
old `audit/` objects too, but keep it well past the longest plan you allow (`plan_expires_after`
is at most 90 days): a plan's "applied once" is remembered by the history, and a plan applied
whose record had expired could be applied again.

A run costs a handful of requests. For a run of N steps that takes T seconds, about 2N+6
writes (the lock, the state before and after each step, the audit lines) and one more every 30
seconds, with two or three reads. A ten-step run of five minutes is about 36 writes: at S3
Standard's list price in us-east-1 at the time of writing, $0.005 per thousand, that is less than
a fiftieth of a cent, and storage is a few kilobytes a run. `runs` is a few list requests and
the objects it shows. Prices differ by provider and region: check yours.
