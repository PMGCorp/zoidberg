package script

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/secret"
)

// runKept runs steps and returns what the run keeps and shows: the state file,
// the history, the output and the error.
func runKept(t *testing.T, steps ...engine.Step) (map[string]string, error) {
	t.Helper()
	dir := t.TempDir()
	state, history := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	r := &engine.Runner{Steps: steps, StatePath: state, AuditPath: history}
	var out bytes.Buffer
	err := r.Run(t.Context(), &engine.Env{Out: &out})
	kept := map[string]string{"output": out.String()}
	if err != nil {
		kept["error"] = err.Error()
	}
	for name, path := range map[string]string{"state": state, "history": history} {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		kept[name] = string(data)
	}
	return kept, err
}

// A KEY=VALUE line can't hold a secret's line end, and $(...) or an unquoted
// word drops what is around it.
func TestAnOutputHoldingATrimmedSecretIsRefused(t *testing.T) {
	const core = "tok-4f9a2c7e"
	secrets := map[string]string{
		"a newline after": core + "\n",
		"CRLF after":      core + "\r\n",
		"spaces around":   "  " + core + "  ",
		"other case":      core + "\n",
	}
	for name, value := range secrets {
		for _, phase := range []string{"check", "apply"} {
			t.Run(name+" in "+phase, func(t *testing.T) {
				write := `echo "token=Bearer "$KEY >> "$ZOIDBERG_OUTPUT_FILE"`
				if name == "other case" {
					write = `echo "token="$KEY | tr a-z A-Z | sed 's/^TOKEN/token/' >> "$ZOIDBERG_OUTPUT_FILE"`
				}
				body := `[ "$1" = ` + phase + ` ] && ` + write + "\n"
				if phase == "apply" {
					body += `[ "$1" = check ] && exit 1` + "\n"
				}
				s := &Step{StepName: "s", Path: writeScript(t, body+"exit 0\n"),
					Secrets: map[string]string{"KEY": "env:K"}, Resolver: secret.Fake{"env:K": value}}
				kept, err := runKept(t, s)
				if err == nil || !strings.Contains(err.Error(), `output "token" holds a secret`) {
					t.Errorf("err = %v", err)
				}
				for where, text := range kept {
					if strings.Contains(strings.ToLower(text), core) {
						t.Errorf("the %s holds the secret: %s", where, text)
					}
				}
			})
		}
	}
}

// An output that holds no secret is saved as written, whatever the secrets are.
func TestAnOrdinaryOutputIsSavedAsWritten(t *testing.T) {
	const value = "a+b c%20d \\n \"e\"\t\x1b[31mf "
	for _, hidden := range []string{"", " ", "\n", "\r\n", "  \t ", "tok-4f9a2c7e\n"} {
		path := writeScript(t, `printf 'k=%s\n' 'a+b c%20d \n "e"'"$(printf '\t\033')"'[31mf ' >> "$ZOIDBERG_OUTPUT_FILE"
`)
		s := &Step{StepName: "s", Path: path,
			Secrets: map[string]string{"KEY": "env:K"}, Resolver: secret.Fake{"env:K": hidden}}
		env := &engine.Env{}
		_, err := s.Check(t.Context(), env)
		// A secret of only white space is still refused where the value holds
		// it as it is.
		if refused := hidden == " "; refused != (err != nil) {
			t.Errorf("secret %q: err = %v", hidden, err)
		}
		if err != nil {
			continue
		}
		var got string
		for _, kv := range env.Outputs() {
			got = kv["k"]
		}
		if got != value {
			t.Errorf("secret %q: output = %q, want %q", hidden, got, value)
		}
	}
}
