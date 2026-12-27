# What zoidberg promises not to break

zoidberg is before 1.0, and it still keeps a promise: a tool that works today should keep working when you
upgrade, and when something has to break, you hear about it at least four weeks before, in words you can act on.
This page says what the promise covers, what it does not, and how a break is announced. It is for
someone deciding whether to build on zoidberg, and for someone who contributes to it.

In short:

- A **patch** release (`v0.29.1`) never breaks anything. It fixes bugs, and may close a security hole.
- A **minor** release (`v0.29.0`) breaks only a part marked experimental, or something that a minor
  release at least four weeks earlier marked `Deprecated:` and that [Upgrading](upgrading.md) lists. Two exceptions, both
  said in [Upgrading](upgrading.md): a floor can rise (rule 4 below), and the maintainer can decide a
  break that skips the deprecation (rule 5).
- Files zoidberg writes and reads keep what they have, and only gain.
- A run an older release started still resumes on the next one.
- Releases are small and frequent: about one every two to four days. You can stay on one and skip the rest.

## The Go packages

A tool imports these packages. The first list is **stable**: its exported names, types, methods and
fields keep working across minor releases, under the rules below. The second is **experimental**: it may
change in any minor release, and [Upgrading](upgrading.md) says when it does.

Stable packages:

- `cli`
- `engine`
- `shell`
- `script`
- `sqlstep`
- `sqlexec`
- `mysqlexec`
- `mssqlexec`
- `httpexec`
- `sshexec`
- `files`
- `secret`
- `processtest`

Experimental packages:

- `store`: where a tool keeps state, locks and the audit log. It is an interface a team could implement, and nobody outside this repository does yet, so what it should promise is not settled.
- `s3store`: the S3 backing for shared state. What you rely on is the flags and the [targets file](reference/targets-file.md), and the import path `github.com/PMGCorp/zoidberg/s3store`, which a tool imports to turn it on: those stay. The Go names inside the package may change.
- `skills`: the files of the zoidberg skill, embedded in the `zoidberg` command. What you rely on is `zoidberg skill install`, which is promised below, not this package's Go names.

A type from an experimental package that appears in a stable package's exported API is stable there: `store.Dir` is in the signature of `engine.Abandon` and in the fields `engine.Options.Dir` and `engine.Runner.Dir`, so changing it breaks `engine`. The check compares `engine`'s own declarations, so it sees a changed field or signature in `engine` but not a change inside `store.Dir` (a method added or removed); review holds that. The parts of `store` that no stable signature mentions are free to change.

`examples/`, `cmd/` and `internal/` are not a Go API. `cmd/zoidberg` is a command, covered below.

The stable list is kept in one file, `.github/api-stable.txt`, which the check below reads. A test fails
if this page and that file disagree, or if a package is on neither list.

Two things about how Go code uses these packages:

- Write struct literals with field names (`engine.Limits{Timeout: time.Minute}`). A stable struct may gain a field, and a literal without names then stops compiling.
- A type of yours that implements a stable interface (`engine.Step`, the executors, `shell.EnvRunner`, `secret.Resolver`) keeps working: a stable interface gains no method. New behaviour arrives as a second, optional interface that zoidberg looks for, as `Lint` and `Siblings` did.

## Files, output and commands

For each of these, "stable" means the same thing: what is there stays and keeps its meaning. A new field,
event, flag, exit code or variable may appear, so a reader or script must ignore what it does not know.

| What | The promise | Where it is described |
|---|---|---|
| The audit log, `audit.jsonl` | No field is removed, renamed or given another meaning. A reader skips a line it doesn't understand. | [The audit log](reference/audit-log.md) |
| JSON events (`--output json`) | While `"v"` is 1, no field or event is removed, renamed or re-meant. A change that could break a reader gets a new `"v"`. | [JSON events](reference/json-events.md) |
| The state file | A run started by one release resumes on the next. | [Upgrading](upgrading.md) |
| The targets file | A field keeps its meaning. A newer file may use a field an older tool does not know, and the older tool refuses it by name. | [The targets file](reference/targets-file.md) |
| Inventory output | As the targets file. | [Inventory output](reference/inventory-output.md) |
| A script step's environment | `ZOIDBERG_PARAM_<NAME>`, `ZOIDBERG_OUTPUT_<STEP>_<KEY>`, `ZOIDBERG_OUTPUT_FILE` and the secrets by name keep their names and the way a name is turned into one. `ZOIDBERG_CONFIG`, `ZOIDBERG_STATE_DIR` and `ZOIDBERG_SIGNAL_CHILD` are internal. | [Script steps](guides/script-steps.md) |
| Exit codes | A code never changes meaning. | [Exit codes](reference/exit-codes.md) |
| A tool's command line | `<tool> <system> <resource> <action>`, its flags, and `runs`, `docs`, `lint`, `check` and `apply` don't go away or change meaning. | [Commands and flags](reference/commands.md) |
| The `zoidberg` command | `init`, `new`, `record`, `release-setup` and `skill install` keep their meaning. The files `init` and `new` write for you may change: they are yours once written. | [The zoidberg command](reference/zoidberg-command.md) |

Behaviour is covered too, not only names. A change that could make a tool that worked fail, such as a
check that is now stricter, comes with a way out where one can be made (an opt-out, or a lint finding
four weeks before) and an entry in [Upgrading](upgrading.md) that says what to do.

## The rules

1. **A patch never breaks.** One exception: a fix for a security problem may refuse more than before, with an entry in [Upgrading](upgrading.md).
2. **A minor may break an experimental part.** It may break a stable part only if a minor release at least four weeks earlier marked it `Deprecated:` in its doc comment, naming what to use instead, and [Upgrading](upgrading.md) lists the removal.
3. **A format gains and never loses.** Fields and events may be added; none is removed, renamed or re-meant under the same version.
4. **A floor can rise in a minor release.** The oldest Go that zoidberg supports ([Go versions](install.md#go-versions)), or a database or server version a driver needs, may be raised in a minor release, said in [Upgrading](upgrading.md), and never in a patch.
5. **A break without the deprecation is the maintainer's decision.** It is allowed only with a line in the Unreleased section of [Upgrading](upgrading.md) that starts `**Breaking, no deprecation:**`, names the symbol and says why.
6. **A run resumes.** An unfinished run of release N resumes on N+1. What release N does with state that N+1 wrote is not promised: upgrade everyone who shares state (an S3 bucket) at the same time.

After 1.0 the Go rule applies: a stable part breaks only in a new major version. That is not decided here.

## How a break is announced

A part is **deprecated** in one release and removed in a later one, at least four weeks after. In the first release, its doc comment
starts a paragraph with `Deprecated:` and names the replacement, and [Upgrading](upgrading.md) says what
to change. In the later release, the removal is in the Unreleased section of [Upgrading](upgrading.md)
as a line that starts `**Breaking:**` and names the symbol as `package.Name`, for example `engine.Foo`.

## What is checked

The CI job `api-compat` compares the exported API of every stable package with the newest release tag
(`.github/api-compat.sh`, using `apidiff`). If something was removed or changed incompatibly it fails,
unless the symbol was `Deprecated:` in that release and the removal has its `**Breaking:**` line, or the
maintainer has written a `**Breaking, no deprecation:**` line for it. The failure says which symbol,
and the ways out. Experimental packages are not checked.

What it does **not** see: behaviour, the formats above, and how long ago a part was deprecated. It reads Go
declarations only. Those are held by review, and by two tests: one resumes a run that release v0.21.0 started, and one pins the
JSON events of a run field by field.

`api-compat` is not a required check today: a pull request can merge with it red. It becomes required
after it has passed on a few pull requests. That is a setting of the repository and the maintainer's
decision, not made yet.

## Releases

While zoidberg is before 1.0, a release comes about every two to four days, when something is ready: a
minor release when it adds a feature, a patch when it only fixes. The numbers count up one at a time.

You don't have to take each one. Pin the version in your tool's `go.mod`, stay on it as long as you like,
and when you move, read the sections of [Upgrading](upgrading.md) between yours and the new one. Fixes go
into the newest release only, so a fix you need can mean moving to a newer minor.

Until v0.28.3 this page said that a minor release comes at most every four weeks. That is no longer so. What
those four weeks gave you stays: the time between hearing of a break and meeting it.

A measurement of the exported API of each package against the release before it, from v0.6.0 to v0.21.0,
found 8 incompatible changes in all, none since v0.10.0: so what filled [Upgrading](upgrading.md)
was behaviour, and that is why the promise covers behaviour and files, not only names.
