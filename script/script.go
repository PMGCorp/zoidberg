// Package script makes a step from any executable that answers check and
// apply, so a team's existing Bash, Python or PowerShell scripts become
// steps without being rewritten.
//
// The step runs Path, then Args, then the word check or apply:
//
//	<script> check   exit 0: done; exit 1: not done; anything else is an error
//	<script> apply   exit 0: success; anything else is an error
//
// The step UndoStep returns runs the same script with the words check-undone
// and undo.
//
// The script gets the tool's environment, without any ZOIDBERG_ variables
// it inherited (from a shell, or from an outer run), plus these:
//
//	ZOIDBERG_PARAM_<NAME>         each of the action's parameters
//	ZOIDBERG_OUTPUT_<STEP>_<KEY>  each output earlier steps set
//	ZOIDBERG_OUTPUT_FILE          a file to write this step's outputs to
//	<name>                        each of Secrets, resolved, under the name given
//
// <NAME>, <STEP> and <KEY> are the names upper-cased, with every character
// other than A-Z, 0-9 and _ replaced by _: the output "id" of the step
// "create-db" is ZOIDBERG_OUTPUT_CREATE_DB_ID. Two names that map to the
// same variable are an error.
//
// To set outputs, the script writes lines KEY=VALUE to the file named by
// ZOIDBERG_OUTPUT_FILE, in check or check-undone (when it exits 0 or 1),
// apply or undo. A value runs to the end of its line, so it can't hold a
// newline. Outputs are for IDs, names and paths: a value that holds one of
// the step's secrets, or a password, secret, token or key, of 8 characters or
// more, of a credential made for the run, is refused.
//
// Cancelling works as for shell commands: a Ctrl-C typed in the terminal
// reaches the script and what it runs; a SIGINT or SIGTERM sent only to the
// tool, or the step's timeout, stops the script and every process it
// started that hasn't left its process tree, background processes
// included, except processes the tool can't signal, such as what
// sudo runs. The script stays in the tool's process group so that sudo or
// ssh in it can still ask for a password on the terminal. Only the first
// 1 MiB of its stdout and of its stderr is kept.
//
// Secrets reach the script only through the environment, never its command
// line, which other users of the machine can see. After the script exits,
// its stdout is written to env.Out and its stderr to env.Prompt (stderr in
// the cli), both with the step's secrets replaced by [redacted], and so are
// errors.
package script

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/cred"
	"github.com/PMGCorp/zoidberg/internal/limit"
	"github.com/PMGCorp/zoidberg/internal/redact"
	"github.com/PMGCorp/zoidberg/internal/shellquote"
	"github.com/PMGCorp/zoidberg/secret"
	"github.com/PMGCorp/zoidberg/shell"
)

// Step is an engine.Step that runs a script for its check and apply.
type Step struct {
	StepName string
	// Path is the executable: a script with a #! line, or any program.
	Path string
	// Args go between Path and check or apply, for example a script file
	// when Path is an interpreter: Path "python3", Args ["rotate.py"].
	Args []string
	// Secrets maps environment variable names to secret references, such as
	// "PGPASSWORD": "keychain:pgops/admin". They are resolved on every run
	// of the script.
	Secrets map[string]string
	// Resolver resolves Secrets. Nil means &secret.Local{}.
	Resolver secret.Resolver
	// Exec runs the script. Nil means shell.Exec{}; tests can use a
	// shell.Fake.
	Exec shell.EnvRunner
}

func (s *Step) Name() string { return s.StepName }

// Doc returns the command lines for check and apply and the secrets the
// script gets, as references, for docs.
func (s *Step) Doc() string { return s.doc("check", "apply") }

// doc is Doc for the words the script is run with as check and apply.
func (s *Step) doc(check, apply string) string {
	lines := []string{"check: " + s.argv(check), "apply: " + s.argv(apply)}
	for _, name := range slices.Sorted(maps.Keys(s.Secrets)) {
		lines = append(lines, "secret: "+name+" from "+s.Secrets[name])
	}
	return strings.Join(lines, "\n")
}

// argv is the command line the script is run with for word.
func (s *Step) argv(word string) string {
	return shellquote.Join(slices.Concat([]string{s.Path}, s.Args, []string{word})...)
}

func (s *Step) Check(ctx context.Context, env *engine.Env) (bool, error) {
	code, err := s.run(ctx, env, "check")
	if err != nil {
		return false, err
	}
	return code == 0, nil
}

func (s *Step) Apply(ctx context.Context, env *engine.Env) error {
	_, err := s.run(ctx, env, "apply")
	return err
}

// UndoStep returns the step that undoes s, by the same script, for
// [engine.Undo]: engine.Undo(s, s.UndoStep()). It runs Path, then Args, then:
//
//	<script> check-undone   exit 0 with "yes" written to the file that
//	                        ZOIDBERG_UNDONE_FILE names: undone; exit 1: not
//	                        undone; anything else is an error
//	<script> undo           exit 0: success; anything else is an error
//
// check-undone must say undone when apply never ran or changed nothing, and
// not undone while any part of the change is left. The file is required so
// that a script that does nothing for a word it doesn't know, and exits 0,
// fails the step instead of passing as undone.
//
// The script gets the parameters and s's secrets, and no output of the run
// being undone, its own step's included: only what the undoing itself has set.
// The undo has none of s's limits: give it its own with [engine.Limit].
func (s *Step) UndoStep() engine.Step { return undoStep{s} }

type undoStep struct{ s *Step }

func (u undoStep) Name() string { return u.s.StepName }

func (u undoStep) Doc() string { return u.s.doc("check-undone", "undo") }

// CheckName is for the runner's error when the undo ran and left something:
// the undo has the step's own name, so the error says which command looked.
func (u undoStep) CheckName() string { return u.s.argv("check-undone") }

func (u undoStep) Check(ctx context.Context, env *engine.Env) (bool, error) {
	code, err := u.s.run(ctx, env, "check-undone")
	if err != nil {
		return false, err
	}
	return code == 0, nil
}

func (u undoStep) Apply(ctx context.Context, env *engine.Env) error {
	_, err := u.s.run(ctx, env, "undo")
	return err
}

// maxOutputFile is the most of the output file that is read.
const maxOutputFile = 1 << 20

// maxValue is the longest output value a script may set.
const maxValue = 64 << 10

// maxErrorText is the most of the script's stderr kept in an error.
const maxErrorText = 4096

// run runs the script for phase and returns its exit code: 0, or 1 for a
// check that says not done (or not undone). Any other outcome is an error.
func (s *Step) run(ctx context.Context, env *engine.Env, phase string) (int, error) {
	if s.Path == "" {
		return 0, errors.New("no script path")
	}
	vars, secrets, err := s.environ(ctx, env)
	if err != nil {
		return 0, err
	}
	output, err := tempFile("zoidberg-output-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(output)
	vars = append(vars, "ZOIDBERG_OUTPUT_FILE="+output)
	undone := ""
	if phase == "check-undone" {
		if undone, err = tempFile("zoidberg-undone-*"); err != nil {
			return 0, err
		}
		defer os.Remove(undone)
		vars = append(vars, "ZOIDBERG_UNDONE_FILE="+undone)
	}

	stdout, stderr, err := s.executor().RunEnv(ctx, vars, s.Path, append(slices.Clone(s.Args), phase)...)
	// An output may hold neither the step's secrets nor another step's.
	refused := slices.Concat(secrets, cred.RunSecrets(ctx))
	// Another step's credential is kept out of what is shown too: cut through,
	// at the limit or in the error below, nothing later would find the part left.
	secrets = append(secrets, cred.RunValues(ctx)...)
	// Output at the limit was cut there, maybe through a secret.
	forms := redact.Forms(secrets)
	shownOut := shown(stdout, forms)
	shownErr := shown(stderr, forms)
	if env != nil {
		// stdout to the run's output, stderr to the operator (stderr in the
		// cli), as when the script runs in a terminal.
		if env.Out != nil {
			io.WriteString(env.Out, shownOut)
		}
		if w := cmp.Or[io.Writer](env.Prompt, env.Out); w != nil {
			io.WriteString(w, shownErr)
		}
	}

	code, how := 0, ""
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		code, how = exit.Code, fmt.Sprintf("exit status %d", exit.Code)
		if exit.Signal != "" {
			how = "ended by a signal (" + exit.Signal + ")"
		}
	}
	switch {
	case code == 1 && (phase == "check" || phase == "check-undone"):
	case code != 0:
		msg := fmt.Sprintf("%s %s: %s", s.Path, phase, how)
		if e := strings.TrimSpace(shownErr); e != "" {
			if len(e) > maxErrorText {
				// The error goes into the audit log: keep its end, which
				// usually says what went wrong.
				e = "..." + strings.ToValidUTF8(e[len(e)-maxErrorText:], "")
			}
			msg += ": " + e
		}
		return 0, errors.New(msg)
	case err != nil:
		// The script didn't run or was stopped: not found, not executable,
		// cancelled. Errors from RunEnv hold the argv, which has no secrets.
		return 0, err
	}
	if phase == "check-undone" && code == 0 && !saidYes(undone) {
		// Never tried again: a script that doesn't know the word may have done
		// its work, and would do it once more.
		return 0, engine.NoRetry(fmt.Errorf("%s %s: exit status 0, but it didn't write \"yes\" to $ZOIDBERG_UNDONE_FILE: does it answer %s?", s.Path, phase, phase))
	}
	if err := s.readOutputs(output, env, refused); err != nil {
		err = fmt.Errorf("%s %s: %w", s.Path, phase, err)
		if phase == "apply" || phase == "undo" {
			// The change was made: another attempt would make it again.
			err = engine.NoRetry(err)
		}
		return 0, err
	}
	return code, nil
}

// tempFile makes an empty file for the script to write to.
func tempFile(pattern string) (string, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	return f.Name(), f.Close()
}

// saidYes reports whether the file holds yes, white space around it aside.
func saidYes(path string) bool {
	const most = 64 // bytes: a longer file says something else
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	return err == nil && len(data) <= most && strings.TrimSpace(string(data)) == "yes"
}

// shown is what may be shown of a script's stdout or stderr: redacted, and
// saying so when it was cut at the limit, maybe through a secret.
func shown(b []byte, forms []string) string {
	return redact.Output(b, forms, limit.Max)
}

// environ returns the variables for the script and the secret values in
// them.
func (s *Step) environ(ctx context.Context, env *engine.Env) ([]string, []string, error) {
	vars := map[string]string{} // name -> value
	from := map[string]string{} // name -> what it came from, for collisions
	add := func(name, value, source string) error {
		if other, ok := from[name]; ok {
			return fmt.Errorf("%s and %s are both passed as %s", other, source, name)
		}
		vars[name], from[name] = value, source
		return nil
	}
	for name, value := range env.Params() {
		if err := add("ZOIDBERG_PARAM_"+envName(name), value, fmt.Sprintf("parameter %q", name)); err != nil {
			return nil, nil, err
		}
	}
	for step, kv := range env.Outputs() {
		for key, value := range kv {
			// Any step can set an output; a script gets it as an environment
			// variable, which can't hold NUL and, on Linux, 128 KiB.
			switch {
			case strings.ContainsRune(key, 0) || strings.ContainsRune(value, 0):
				return nil, nil, fmt.Errorf("output %q of step %q holds a NUL byte, which a script can't get", key, step)
			case len(value) > maxValue:
				return nil, nil, fmt.Errorf("output %q of step %q is longer than %d bytes, which a script can't get", key, step, maxValue)
			}
			if err := add("ZOIDBERG_OUTPUT_"+envName(step)+"_"+envName(key), value, fmt.Sprintf("output %q of step %q", key, step)); err != nil {
				return nil, nil, err
			}
		}
	}
	var secrets []string
	for _, name := range slices.Sorted(maps.Keys(s.Secrets)) {
		if !validName.MatchString(name) || strings.HasPrefix(name, "ZOIDBERG_") {
			return nil, nil, fmt.Errorf("secret variable name %q: want letters, digits and _, not starting with a digit or ZOIDBERG_", name)
		}
		value, err := s.resolver().Resolve(ctx, s.Secrets[name])
		if err != nil {
			return nil, nil, err
		}
		if err := add(name, value, fmt.Sprintf("secret %q", s.Secrets[name])); err != nil {
			return nil, nil, err
		}
		secrets = append(secrets, value)
	}
	var list []string
	for _, kv := range os.Environ() {
		// Only this run sets ZOIDBERG_ variables: an inherited one would look
		// like this run's parameter or output.
		if !strings.HasPrefix(kv, "ZOIDBERG_") {
			list = append(list, kv)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		list = append(list, name+"="+vars[name])
	}
	return list, secrets, nil
}

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envName maps a name to the part of a variable name it becomes.
func envName(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			return r
		}
		return '_'
	}, s)
}

// readOutputs sets the outputs the script wrote as KEY=VALUE lines.
func (s *Step) readOutputs(path string, env *engine.Env, secrets []string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxOutputFile+1))
	if err != nil {
		return err
	}
	if len(data) > maxOutputFile {
		return fmt.Errorf("the output file is larger than %d bytes", maxOutputFile)
	}
	// A line can't hold a secret's line end, and a shell drops the white space
	// around a word, so the secrets are also looked for as redact writes them.
	holds := redact.Holder(secrets)
	var outputs [][2]string
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(nil, maxOutputFile)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return fmt.Errorf("output file line %d: want KEY=VALUE", n)
		}
		switch {
		case strings.ContainsRune(key, 0) || strings.ContainsRune(value, 0):
			// A later script gets it as an environment variable, which can't
			// hold NUL: refuse it here, where it was made.
			return fmt.Errorf("output %q holds a NUL byte", key)
		case len(value) > maxValue:
			// Linux limits one environment string to 128 KiB.
			return fmt.Errorf("output %q is longer than %d bytes; outputs are for IDs, names and paths", key, maxValue)
		}
		if holds(value) {
			return fmt.Errorf("output %q holds a secret; output a secret reference instead", key)
		}
		outputs = append(outputs, [2]string{key, value})
	}
	if err := sc.Err(); err != nil {
		return err
	}
	// Set them only once all pass, so a step never leaves some.
	for _, o := range outputs {
		env.SetOutput(o[0], o[1])
	}
	return nil
}

func (s *Step) resolver() secret.Resolver {
	if s.Resolver == nil {
		return &secret.Local{}
	}
	return s.Resolver
}

func (s *Step) executor() shell.EnvRunner {
	if s.Exec == nil {
		return shell.Exec{}
	}
	return s.Exec
}
