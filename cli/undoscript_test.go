package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/script"
)

// The undo that --undo-on-failure runs, in the same process as the run, gets
// no output of that run, as a --revert gets none.
func TestUndoOnFailureGivesAScriptUndoNoOutputs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	t.Setenv("MARK_DIR", dir)
	path := filepath.Join(dir, "make.sh")
	body := `#!/bin/sh
echo "$1 id=${ZOIDBERG_OUTPUT_MAKE_ID-none}" >>"$MARK_DIR/seen"
m="$MARK_DIR/made"
case "$1" in
check) [ -f "$m" ] ;;
apply) : >"$m"; echo id=42 >"$ZOIDBERG_OUTPUT_FILE" ;;
check-undone)
	[ ! -f "$m" ] || exit 1
	echo yes >"$ZOIDBERG_UNDONE_FILE"
	;;
undo) rm -f "$m" ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	systems := []System{{Name: "notes", Resources: []Resource{{Name: "site", Actions: []Action{{
		Name: "publish",
		Build: func(Values) ([]engine.Step, error) {
			s := &script.Step{StepName: "make", Path: path}
			broken := &script.Step{StepName: "broken", Path: "/bin/sh", Args: []string{"-c", "exit 2"}}
			return []engine.Step{engine.Undo(s, s.UndoStep()), broken}, nil
		},
	}}}}}}
	_, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "notes", "site", "publish", "--undo-on-failure")
	if err == nil || !strings.Contains(errOut, "undoing the steps it changed") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "made")); err == nil {
		t.Errorf("not undone:\n%s", errOut)
	}
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	want := "check id=none\napply id=none\ncheck id=42\ncheck-undone id=none\nundo id=none\ncheck-undone id=none\n"
	if string(seen) != want {
		t.Errorf("seen:\n%s\nwant\n%s", seen, want)
	}
}

// A script's undo runs under the step's name, so the docs don't say the step is
// undone by itself. An undo with its own name is still named.
func TestDocsOfAScriptUndo(t *testing.T) {
	systems := []System{{Name: "notes", Resources: []Resource{{Name: "site", Actions: []Action{{
		Name: "publish",
		Build: func(Values) ([]engine.Step, error) {
			s := &script.Step{StepName: "make", Path: "make.sh"}
			other := &script.Step{StepName: "other", Path: "other.sh"}
			clean := &script.Step{StepName: "clean", Path: "clean.sh"}
			return []engine.Step{engine.Undo(s, s.UndoStep()), engine.Undo(other, clean)}, nil
		},
	}}}}}}
	out, err := run(t, t.TempDir(), systems, "docs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Undone, when a run is reverted:\n",
		"Undone, when a run is reverted, by `clean`:\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}
