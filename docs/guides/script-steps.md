# Script steps

`script.Step` turns a script you already have into a step, in any language, as long as it
answers `check` and `apply`, and two more words to
[undo what it did](#undoing-a-script-step). In the example tool, [`examples/guide`](../../examples/guide):

```go
engine.Purpose(&script.Step{
	StepName: "upload",
	Path:     filepath.Join(stepsDir, "upload.sh"),
	Secrets:  map[string]string{"UPLOAD_TOKEN": "env:GUIDE_UPLOAD_TOKEN"},
}, "the CDN serves the release from its upload"),
```

(`engine.Purpose` gives the step a line on why it is there, for the
[docs](documenting-actions.md#documenting-an-action).)

The step runs `Path`, then `Args`, then the word `check` or `apply`. For a script that needs an
interpreter, set `Path: "python3", Args: []string{"rotate.py"}`. The script is
[`examples/guide/steps/upload.sh`](../../examples/guide/steps/upload.sh):

```sh
#!/bin/sh
# Uploads the release the build step made. A real script would send it with
# curl and the token; this one copies it to $TMPDIR/zoidberg-guide/uploaded.
set -eu
dest="${TMPDIR:-/tmp}/zoidberg-guide/uploaded/$ZOIDBERG_PARAM_VERSION"
case "$1" in
check)
	[ -f "$dest/index.html" ] || exit 1
	echo "url=file://$dest" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
apply)
	: "${UPLOAD_TOKEN:?set GUIDE_UPLOAD_TOKEN}"
	mkdir -p "$dest.tmp"
	cp "$ZOIDBERG_OUTPUT_BUILD_DIR/index.html" "$dest.tmp/"
	rm -rf "$dest" && mv "$dest.tmp" "$dest"
	echo "uploaded $ZOIDBERG_PARAM_VERSION"
	echo "url=file://$dest" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
*)
	echo "upload.sh: unknown word: $1" >&2
	exit 2
	;;
esac
```

**Exit codes.** `check` exits 0 when the step is done and 1 when it isn't; anything else is an
error that fails the step. `apply` exits 0 on success; anything else is an error. The script
above reads the build step's output only in `apply`: in a dry run, `check` runs before the
build has made one.

**Environment.** The script gets the tool's environment, without any `ZOIDBERG_` variables
it inherited, plus:

| Variable | Value |
|---|---|
| `ZOIDBERG_PARAM_<NAME>` | each of the action's parameters |
| `ZOIDBERG_OUTPUT_<STEP>_<KEY>` | each output earlier steps set |
| `ZOIDBERG_OUTPUT_FILE` | a file to write this step's outputs to |
| `ZOIDBERG_UNDONE_FILE` | for [`check-undone`](#undoing-a-script-step) only: a file to write `yes` to |
| each name in `Secrets` | the secret its reference resolves to |

Names are upper-cased, with every character other than ASCII letters, digits and `_` replaced by
`_`: the build step's output `dir` is `ZOIDBERG_OUTPUT_BUILD_DIR`, and the parameter `version` is
`ZOIDBERG_PARAM_VERSION`. Two names that end up the same are an error.

**Outputs.** Write `KEY=VALUE` lines to `$ZOIDBERG_OUTPUT_FILE`, in `apply` or `undo`, or in a
`check` or `check-undone` that exits 0 or 1; the script above writes `url` in `check` and `apply`,
as a check that says done should. A value runs to the end of its line. An output is refused when it
holds one of the step's secrets, or a password, secret, token or key, of 8 characters or more, of a
credential made for the run for any step, as it is or written another way, such as without the
newline it ends in, URL-escaped or in upper case.
It is also refused when it has a NUL byte or more than 64 KiB: later scripts get each output as
an environment variable, and Linux limits one to 128 KiB. Every earlier output goes to every later script step, so keep them
few and small.

**Secrets** reach the script only in its environment, never its command line, which other users
of the machine can see. They are resolved on every run of the script, `check` included, which
is why the dry run above failed without the token.

**Output.** The script's stdout goes to the tool's stdout (stderr with `--output json`) and its
stderr to the tool's stderr, both after it exits, with its secrets replaced by `[redacted]`;
so do errors. Only the first 1 MiB of each is kept, followed by `[output cut at 1 MiB]` when it
reached that.

**Stopping.** A Ctrl-C typed on the terminal reaches the script and everything it runs, since
scripts stay in the tool's process group (so that `sudo` and `ssh` in them can still ask for a
password). A SIGINT, SIGTERM or SIGHUP sent only to the tool, or the step's timeout, stops the
script and everything it started that is still running under it, background processes
(`cmd &`) included, except processes it can't signal, such as what `sudo` runs, and ones that
left its process tree, such as a daemon.

## Undoing a script step

A script can answer for its undo too. `UndoStep` makes the step that undoes a script step, by
the same script, for `engine.Undo`, so that [`--revert`](rollback.md) and `--undo-on-failure`
can take its change back. [`examples/script`](../../examples/script) has two scripts that pass
an output from one to the other, and each undoes its own change:

```go
write := &script.Step{StepName: "write-greeting", Path: filepath.Join(stepsDir, "write-greeting.sh")}
upload := &script.Step{
	StepName: "upload",
	Path:     filepath.Join(stepsDir, "upload.sh"),
	Secrets:  map[string]string{"API_TOKEN": "env:GREET_TOKEN"},
}
return []engine.Step{
	engine.Undo(write, write.UndoStep()),
	engine.Undo(upload, upload.UndoStep()),
}, nil
```

The undo runs the script with two more words:

| Word | Exit 0 | Exit 1 | Anything else |
|---|---|---|---|
| `check-undone` | undone, when the script wrote `yes` to `$ZOIDBERG_UNDONE_FILE` | not undone | an error |
| `undo` | success | an error | an error |

[`write-greeting.sh`](../../examples/script/steps/write-greeting.sh) answers all four:

```sh
#!/bin/sh
# Writes "hello <name>" to a file and outputs the file's path as "path".
# When a run is reverted, removes the file.
set -eu
file="${TMPDIR:-/tmp}/zoidberg-script-demo/$ZOIDBERG_PARAM_NAME.txt"
case "$1" in
check)
	[ -f "$file" ] || exit 1
	echo "path=$file" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
apply)
	mkdir -p "$(dirname "$file")"
	echo "hello $ZOIDBERG_PARAM_NAME" >"$file"
	echo "wrote $file"
	echo "path=$file" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
check-undone)
	[ ! -e "$file" ] || exit 1
	echo yes >"$ZOIDBERG_UNDONE_FILE"
	;;
undo)
	rm -f "$file"
	echo "removed $file"
	;;
*)
	echo "write-greeting.sh: unknown word: $1" >&2
	exit 2
	;;
esac
```

- **`check-undone` says undone** when `apply` never ran or changed nothing, and not undone
  while any part of the change is left.
- **The `yes` is required.** An exit 0 without it fails the step, which isn't tried again, so a
  script that does nothing for a word it doesn't know is not read as undone. The file holds
  `yes` and nothing else but white space.
- **End the `case` with a `*)` that exits 2 or more.** With exit 1 there, a script without the
  new words says "not undone": a dry run says `would-apply`, and the revert then fails at
  `undo`. A script written as `if [ "$1" = check ]; then ...; else ...; fi` does its `apply`
  when asked `check-undone`, in a dry run too. The missing `yes` fails the step, but only after
  that: rewrite such a script with `case` before you give it an undo.
- **The undo has no outputs of the run it undoes,** not even its own step's: it gets the parameters,
  the step's secrets and what the revert's own steps set. In an action that another one uses, it
  gets none of what the revert's steps set either. An `apply` that gets an ID it can't work out
  again must be found by name or tag. For a variable the answer depends on, write `: "${NAME:?}"`,
  so that an empty one isn't read as "nothing there".
- **No limits carry over.** Give the undo its own with `engine.Limit(upload.UndoStep(), ...)`.
- An undo that needs other credentials, or another script, is a step of its own in
  `engine.Undo`, as for any step.

To run `kubectl`, `aws` or `gcloud` and read what they print, see [Kubernetes, AWS and Google
Cloud](cloud-clis.md): a check that reads the real state needs more than a script that exits 0.
