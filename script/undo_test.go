package script

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/secret"
	"github.com/PMGCorp/zoidberg/shell"
	"github.com/PMGCorp/zoidberg/store"
)

// made is a script that makes a file and can undo that. Each word it is run
// with is written to the file "calls" beside the other.
const made = `echo "$1" >>"$ZOIDBERG_PARAM_DIR/calls"
m="$ZOIDBERG_PARAM_DIR/made"
case "$1" in
check) [ -f "$m" ] ;;
apply) : >"$m" ;;
check-undone)
	[ ! -f "$m" ] || exit 1
	echo yes >"$ZOIDBERG_UNDONE_FILE"
	;;
undo) rm -f "$m" ;;
*) exit 2 ;;
esac
`

// history runs steps and reverts that run, against one history.
type history struct {
	t      *testing.T
	dir    string
	steps  []engine.Step
	runner engine.Options
}

func newHistory(t *testing.T, steps ...engine.Step) *history {
	dir := t.TempDir()
	return &history{t: t, dir: dir, steps: steps, runner: engine.Options{
		StatePath: filepath.Join(dir, "state.json"),
		AuditPath: filepath.Join(dir, "audit.jsonl"),
		Params:    map[string]string{"dir": dir},
	}}
}

func (h *history) do(steps []engine.Step, reverts string, dry bool) (id, out string, err error) {
	h.t.Helper()
	o := h.runner
	o.Reverts = reverts
	var buf bytes.Buffer
	env := &engine.Env{Out: &buf, DryRun: dry, Observe: func(e engine.Event) {
		if e.Event == "start" {
			id = e.RunID
		}
	}}
	err = (&engine.Runner{Steps: steps, Options: o}).Run(h.t.Context(), env)
	return id, buf.String(), err
}

func (h *history) forward() string {
	h.t.Helper()
	id, out, err := h.do(h.steps, "", false)
	if err != nil {
		h.t.Fatalf("run: %v\n%s", err, out)
	}
	return id
}

func (h *history) revert(id string, dry bool) (string, error) {
	h.t.Helper()
	changes, err := engine.ChangesOf(h.t.Context(), store.Files(h.runner.StatePath, h.runner.AuditPath).Audit(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	_, out, err := h.do(engine.Revert(h.steps, changes.Changed), id, dry)
	return out, err
}

// has reports whether the run's directory holds the file.
func (h *history) has(name string) bool {
	_, err := os.Stat(filepath.Join(h.dir, name))
	return err == nil
}

// calls returns the words the script was run with since the last time.
func (h *history) calls() []string {
	path := filepath.Join(h.dir, "calls")
	data, _ := os.ReadFile(path)
	os.Remove(path)
	return strings.Fields(string(data))
}

func undoable(t *testing.T, body string) (*Step, engine.Step) {
	s := &Step{StepName: "s", Path: writeScript(t, body)}
	return s, engine.Undo(s, s.UndoStep())
}

func TestUndoByTheSameScript(t *testing.T) {
	_, step := undoable(t, made)
	h := newHistory(t, step)
	id := h.forward()
	h.calls()

	out, err := h.revert(id, true)
	if err != nil || !strings.Contains(out, "would-apply undo s") || !h.has("made") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if got := h.calls(); !slices.Equal(got, []string{"check-undone"}) {
		t.Errorf("a dry run ran %q", got)
	}
	out, err = h.revert(id, false)
	if err != nil || !strings.Contains(out, "applied     undo s") || h.has("made") {
		t.Fatalf("revert: %v\n%s", err, out)
	}
	if got := h.calls(); !slices.Equal(got, []string{"check-undone", "undo", "check-undone"}) {
		t.Errorf("a revert ran %q", got)
	}
	out, err = h.revert(id, false)
	if err != nil || strings.Contains(out, "applied") {
		t.Fatalf("second revert: %v\n%s", err, out)
	}
	if got := h.calls(); !slices.Equal(got, []string{"check-undone"}) {
		t.Errorf("a second revert ran %q", got)
	}
}

// Scripts written before check-undone fail: nothing is reported as undone, and
// no attempt after the first runs them again.
func TestUndoByAScriptThatDoesntKnowTheWords(t *testing.T) {
	const log = `echo "$1" >>"$ZOIDBERG_PARAM_DIR/calls"
m="$ZOIDBERG_PARAM_DIR/made"
`
	for name, body := range map[string]string{
		// Does nothing for another word, and exits 0.
		"case without *)": `case "$1" in
check) [ -f "$m" ] ;;
apply) : >"$m" ;;
esac
`,
		// Applies for any word but check.
		"if check else apply": `if [ "$1" = check ]; then [ -f "$m" ]; else : >"$m"; fi
`,
	} {
		t.Run(name, func(t *testing.T) {
			s := &Step{StepName: "s", Path: writeScript(t, log+body)}
			undo := engine.Limit(s.UndoStep(), engine.Limits{Attempts: 3})
			h := newHistory(t, engine.Undo(s, undo))
			id := h.forward()
			h.calls()
			for _, dry := range []bool{true, false} {
				out, err := h.revert(id, dry)
				if err == nil || !strings.Contains(err.Error(), `check-undone: exit status 0, but it didn't write "yes" to $ZOIDBERG_UNDONE_FILE: does it answer check-undone?`) {
					t.Fatalf("dry=%v: %v\n%s", dry, err, out)
				}
				for _, word := range []string{"applied", "skipped", "would-apply", "retrying"} {
					if strings.Contains(out, word) {
						t.Errorf("dry=%v says %s:\n%s", dry, word, out)
					}
				}
				if got := h.calls(); !slices.Equal(got, []string{"check-undone"}) {
					t.Errorf("dry=%v ran %q", dry, got)
				}
				if !h.has("made") {
					t.Errorf("dry=%v: the file is gone", dry)
				}
			}
		})
	}
}

// A script whose *) exits 1 says "not undone": the dry run promises an undo,
// and the revert fails at it.
func TestUndoByAScriptThatExitsOneForAnUnknownWord(t *testing.T) {
	_, step := undoable(t, `case "$1" in
check) [ -f "$ZOIDBERG_PARAM_DIR/made" ] ;;
apply) : >"$ZOIDBERG_PARAM_DIR/made" ;;
*) echo usage >&2; exit 1 ;;
esac
`)
	h := newHistory(t, step)
	id := h.forward()
	out, err := h.revert(id, true)
	if err != nil || !strings.Contains(out, "would-apply undo s") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	out, err = h.revert(id, false)
	if err == nil || !strings.Contains(err.Error(), "undo: exit status 1: usage") || !h.has("made") {
		t.Fatalf("revert: %v\n%s", err, out)
	}
}

func TestCheckUndone(t *testing.T) {
	say := func(text string) string { return `printf '` + text + `' >"$ZOIDBERG_UNDONE_FILE"` }
	for _, tt := range []struct {
		name, body string
		done       bool
		wantErr    string
	}{
		{name: "yes", body: say(`yes`), done: true},
		{name: "yes with white space", body: say(` \nyes\r\n\n`), done: true},
		{name: "no", body: say(`no\n`), wantErr: `didn't write "yes"`},
		{name: "more than yes", body: say(`yes please\n`), wantErr: `didn't write "yes"`},
		{name: "capitals", body: say(`YES`), wantErr: `didn't write "yes"`},
		{name: "nothing", body: `echo yes`, wantErr: `didn't write "yes"`},
		{name: "a long file", body: say(`yes%100s`), wantErr: `didn't write "yes"`},
		{name: "the file removed", body: `rm "$ZOIDBERG_UNDONE_FILE"`, wantErr: `didn't write "yes"`},
		{name: "exit 1", body: `exit 1`},
		{name: "exit 1 with yes", body: say(`yes`) + "\nexit 1"},
		{name: "exit 2", body: say(`yes`) + "\necho oops >&2\nexit 2", wantErr: "check-undone: exit status 2: oops"},
		{name: "a bad output file", body: say(`yes`) + "\n" + `echo nonsense >"$ZOIDBERG_OUTPUT_FILE"`, wantErr: "check-undone: output file line 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &Step{StepName: "s", Path: writeScript(t, tt.body)}
			done, err := s.UndoStep().Check(t.Context(), &engine.Env{})
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatal(err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			case done != tt.done:
				t.Errorf("done = %v", done)
			}
		})
	}
}

func TestUndoThatLeavesSomething(t *testing.T) {
	s, step := undoable(t, strings.Replace(made, `rm -f "$m"`, `:`, 1))
	h := newHistory(t, step)
	id := h.forward()
	out, err := h.revert(id, false)
	// The undo runs under the step's name, so the error says what looked, also
	// for an undo with limits of its own.
	want := "applied, but its check still says not done (" + s.argv("check-undone") + ")"
	if err == nil || !strings.Contains(err.Error(), want) || !h.has("made") {
		t.Fatalf("revert: %v\n%s", err, out)
	}
}

func TestALimitedUndoThatLeavesSomething(t *testing.T) {
	s, _ := undoable(t, strings.Replace(made, `rm -f "$m"`, `:`, 1))
	h := newHistory(t, engine.Undo(s, engine.Limit(s.UndoStep(), engine.Limits{Attempts: 2, Wait: time.Millisecond})))
	id := h.forward()
	out, err := h.revert(id, false)
	want := "(" + s.argv("check-undone") + ")"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("revert: %v\n%s", err, out)
	}
}

// Only check-undone gets a file to say yes in, and an undo gets no output of
// the run being reverted, its own step's included.
func TestUndoVariables(t *testing.T) {
	_, step := undoable(t, `{
	echo "$1 file=${ZOIDBERG_UNDONE_FILE:+set} id=${ZOIDBERG_OUTPUT_S_ID-none}"
} >>"$ZOIDBERG_PARAM_DIR/seen"
m="$ZOIDBERG_PARAM_DIR/made"
case "$1" in
check) [ -f "$m" ] ;;
apply) : >"$m"; echo id=42 >"$ZOIDBERG_OUTPUT_FILE" ;;
check-undone)
	[ ! -f "$m" ] || exit 1
	echo yes >"$ZOIDBERG_UNDONE_FILE"
	;;
undo) rm -f "$m" ;;
esac
`)
	t.Setenv("ZOIDBERG_UNDONE_FILE", "inherited")
	h := newHistory(t, step)
	id := h.forward()
	if out, err := h.revert(id, false); err != nil {
		t.Fatalf("revert: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(h.dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	want := "check file= id=none\n" +
		"apply file= id=none\n" +
		"check file= id=42\n" +
		"check-undone file=set id=none\n" +
		"undo file= id=none\n" +
		"check-undone file=set id=none\n"
	if string(data) != want {
		t.Errorf("seen:\n%s\nwant\n%s", data, want)
	}
}

// What an undo writes as outputs is kept for the undos after it, and a bad
// output file after an undo is not tried again.
func TestUndoOutputs(t *testing.T) {
	first := &Step{StepName: "first", Path: writeScript(t, `m="$ZOIDBERG_PARAM_DIR/first"
case "$1" in
check) [ -f "$m" ] ;;
apply) : >"$m" ;;
check-undone)
	[ ! -f "$m" ] || exit 1
	echo yes >"$ZOIDBERG_UNDONE_FILE"
	;;
undo) echo "after ${ZOIDBERG_OUTPUT_UNDO_SECOND_ID:?}"; rm "$m" ;;
esac
`)}
	second := &Step{StepName: "second", Path: writeScript(t, `m="$ZOIDBERG_PARAM_DIR/second"
case "$1" in
check) [ -f "$m" ] ;;
apply) : >"$m" ;;
check-undone)
	[ ! -f "$m" ] || exit 1
	echo yes >"$ZOIDBERG_UNDONE_FILE"
	;;
undo) echo id=7 >"$ZOIDBERG_OUTPUT_FILE"; rm "$m" ;;
esac
`)}
	h := newHistory(t, engine.Undo(first, first.UndoStep()), engine.Undo(second, second.UndoStep()))
	id := h.forward()
	out, err := h.revert(id, false)
	if err != nil || !strings.Contains(out, "after 7") {
		t.Fatalf("revert: %v\n%s", err, out)
	}

	tries := 0
	fake := &shell.Fake{EnvFunc: func(argv, env []string) ([]byte, []byte, error) {
		if argv[len(argv)-1] == "check-undone" {
			return nil, nil, &shell.ExitError{Code: 1}
		}
		tries++
		for _, kv := range env {
			if path, ok := strings.CutPrefix(kv, "ZOIDBERG_OUTPUT_FILE="); ok {
				return nil, nil, os.WriteFile(path, []byte("nonsense\n"), 0o600)
			}
		}
		return nil, nil, errors.New("no output file")
	}}
	s := &Step{StepName: "s", Path: "s.sh", Exec: fake}
	_, _, err = newHistory(t).do([]engine.Step{engine.Limit(s.UndoStep(), engine.Limits{Attempts: 3})}, "", false)
	if err == nil || !strings.Contains(err.Error(), "s.sh undo: output file line 1") || tries != 1 {
		t.Errorf("tries = %d, err = %v", tries, err)
	}
}

// A shell.Fake says "undone" by writing the file, as a script does.
func TestUndoWithAFake(t *testing.T) {
	said, file := false, ""
	fake := &shell.Fake{EnvFunc: func(_, env []string) ([]byte, []byte, error) {
		for _, kv := range env {
			if path, ok := strings.CutPrefix(kv, "ZOIDBERG_UNDONE_FILE="); ok && said {
				file = path
				return nil, nil, os.WriteFile(path, []byte("yes"), 0o600)
			}
		}
		return nil, nil, nil
	}}
	s := &Step{StepName: "s", Path: "py", Args: []string{"s.py"}, Exec: fake,
		Secrets: map[string]string{"TOKEN": "env:T"}, Resolver: secret.Fake{"env:T": "tok-123"}}
	u := s.UndoStep()
	if _, err := u.Check(t.Context(), &engine.Env{}); err == nil {
		t.Error("a fake that writes nothing said undone")
	}
	said = true
	done, err := u.Check(t.Context(), &engine.Env{})
	if err != nil || !done {
		t.Errorf("done = %v, %v", done, err)
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the undone file is still there: %v", err)
	}
	if !slices.Contains(fake.Envs()[0], "TOKEN=tok-123") {
		t.Error("check-undone didn't get the step's secret")
	}
	if err := u.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls := fake.Calls()
	want := []string{"py", "s.py", "undo"}
	if !slices.Equal(calls[len(calls)-1], want) || !slices.Equal(calls[0], []string{"py", "s.py", "check-undone"}) {
		t.Errorf("calls = %q", calls)
	}
	if !slices.Contains(fake.Envs()[len(calls)-1], "TOKEN=tok-123") {
		t.Error("the undo didn't get the step's secret")
	}
}

func TestUndoStepNamesAndDoc(t *testing.T) {
	s := &Step{StepName: "rotate", Path: "rotate.sh", Args: []string{"prod"}, Secrets: map[string]string{"TOKEN": "env:T"}}
	u := s.UndoStep()
	if u.Name() != "rotate" {
		t.Errorf("Name() = %q", u.Name())
	}
	want := "check: rotate.sh prod check-undone\napply: rotate.sh prod undo\nsecret: TOKEN from env:T"
	if got := u.(engine.Documented).Doc(); got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
}

// Another script step given as the undo keeps being run with check and apply.
func TestAnotherScriptAsTheUndo(t *testing.T) {
	fake := &shell.Fake{Func: func(argv []string) ([]byte, []byte, error) {
		if argv[1] == "check" {
			return nil, nil, &shell.ExitError{Code: 1}
		}
		return nil, nil, nil
	}}
	forward := &Step{StepName: "s", Path: "do.sh", Exec: fake}
	back := &Step{StepName: "back", Path: "back.sh", Exec: fake}
	u := engine.UndoOf(engine.Undo(forward, back))
	if _, err := u.Check(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	if err := u.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	if got := fake.Calls(); !slices.Equal(got[0], []string{"back.sh", "check"}) || !slices.Equal(got[1], []string{"back.sh", "apply"}) {
		t.Errorf("calls = %q", got)
	}
}

// check-undone changes nothing, so an output file it got wrong is an error
// that is tried again, unlike one of an apply or an undo.
func TestABadOutputFileAfterCheckUndoneIsTriedAgain(t *testing.T) {
	count := filepath.Join(t.TempDir(), "checks")
	path := writeScript(t, `[ "$1" = check-undone ] || exit 0
echo x >>`+strconv.Quote(count)+`
printf yes >"$ZOIDBERG_UNDONE_FILE"
echo nonsense >"$ZOIDBERG_OUTPUT_FILE"
`)
	s := &Step{StepName: "s", Path: path}
	if _, err := runKept(t, engine.Limit(s.UndoStep(), engine.Limits{Attempts: 3, Wait: time.Millisecond})); err == nil {
		t.Fatal("want the run to fail")
	}
	data, err := os.ReadFile(count)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "x"); n != 3 {
		t.Errorf("checked %d times, want 3", n)
	}
}
