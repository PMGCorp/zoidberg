package sshexec

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/cred"
	"github.com/PMGCorp/zoidberg/internal/limit"
)

// runValue is the value of a credential made for a run. No other text in these
// tests holds any of its characters, so one of them in what is shown is a part
// of the value.
const runValue = "ψωξζλθβγδηκμπρστυφ"

// fetch is a step that only gets a credential made for the run.
type fetch struct{ value string }

func (fetch) Name() string { return "fetch" }
func (f fetch) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	_, err := cred.From(ctx).Get(ctx, "kv/app", func(context.Context) (*cred.Cred, error) {
		return &cred.Cred{ID: "lease-1", Data: []byte(`{"token":"` + f.value + `"}`), Expires: time.Now().Add(time.Hour),
			Revoke: func(context.Context) error { return nil }}, nil
	})
	return true, err
}
func (fetch) Apply(context.Context, *engine.Env) error { return nil }

// direct is a step of someone's own that calls Run and returns what it says.
type direct struct {
	exec    Executor
	command string
}

func (direct) Name() string                                     { return "direct" }
func (direct) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (d direct) Apply(ctx context.Context, _ *engine.Env) error {
	_, _, err := d.exec.Run(ctx, d.command)
	return err
}

// runAfterFetch runs step after one that got a credential holding runValue, and
// returns what the run keeps and shows.
func runAfterFetch(t *testing.T, step engine.Step) map[string]string {
	t.Helper()
	dir := t.TempDir()
	state, history := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	r := &engine.Runner{Steps: []engine.Step{fetch{runValue}, step}, StatePath: state, AuditPath: history}
	var out strings.Builder
	err := r.Run(t.Context(), &engine.Env{Out: &out})
	kept := map[string]string{"output": out.String()}
	if err != nil {
		kept["error"] = err.Error()
	}
	for name, path := range map[string]string{"state": state, "history": history} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		kept[name] = string(data)
	}
	return kept
}

func testClient(t *testing.T) *Client {
	t.Helper()
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })
	return c
}

// printing returns a command that prints text, without the command holding it.
func printing(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "text")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Quote("cat", path)
}

func noPart(t *testing.T, into int, kept map[string]string) {
	t.Helper()
	for where, text := range kept {
		if i := strings.IndexAny(text, runValue); i >= 0 {
			t.Fatalf("cut %d bytes in: the %s shows part of the value: %q", into, where, text[i:min(len(text), i+60)])
		}
	}
}

// An error shows the first 512 bytes of stderr, which may end inside a
// credential another step got.
func TestAnErrorCutAt512ShowsNoPartOfARunCredential(t *testing.T) {
	c := testClient(t)
	for name, step := range map[string]func(string) engine.Step{
		"Step":   func(command string) engine.Step { return &Step{StepName: "s", Exec: c, ApplyCommand: command} },
		"direct": func(command string) engine.Step { return direct{c, command} },
	} {
		t.Run(name, func(t *testing.T) {
			for into := 1; into < len(runValue); into++ {
				kept := runAfterFetch(t, step(printing(t, strings.Repeat("x", 512-into)+runValue)+" >&2; exit 3"))
				if !strings.Contains(kept["error"], "exit status 3: xxx") {
					t.Fatalf("error = %.200q", kept["error"])
				}
				noPart(t, into, kept)
			}
		})
	}
}

// Run keeps 1 MiB of stderr, which may end inside a credential. With white
// space before it, that end is what an error shows.
func TestAnErrorFromStderrCutAt1MiBShowsNoPartOfARunCredential(t *testing.T) {
	c := testClient(t)
	for into := 1; into < len(runValue); into++ {
		command := printing(t, strings.Repeat(" ", limit.Max-into)+runValue) + " >&2; exit 3"
		noPart(t, into, runAfterFetch(t, &Step{StepName: "s", Exec: c, ApplyCommand: command}))
	}
}

// Apply prints what the command printed, which may end inside a credential.
func TestOutputCutAt1MiBShowsNoPartOfARunCredential(t *testing.T) {
	c := testClient(t)
	for into := 1; into < len(runValue); into++ {
		command := printing(t, strings.Repeat("x", limit.Max-into)+runValue)
		kept := runAfterFetch(t, &Step{StepName: "s", Exec: c, ApplyCommand: command})
		if !strings.Contains(kept["output"], "xxx") || kept["error"] != "" {
			t.Fatalf("output = %d bytes, error = %q", len(kept["output"]), kept["error"])
		}
		noPart(t, into, kept)
	}
}

// An ExitError of another Executor carries nothing of the run: the step takes the
// credentials out.
func TestAnotherExecutorsErrorCutAt512ShowsNoPartOfARunCredential(t *testing.T) {
	for into := 1; into < len(runValue); into++ {
		made := &ExitError{Code: 3, Stderr: []byte(strings.Repeat("x", 512-into) + runValue)}
		fake := &Fake{Func: func(string) ([]byte, []byte, error) { return nil, made.Stderr, made }}
		noPart(t, into, runAfterFetch(t, &Step{StepName: "s", Exec: fake, ApplyCommand: "c"}))
		if made.hide != nil {
			t.Fatal("the executor's own error was changed")
		}
	}
}

// What holds no credential is shown byte for byte, control characters and all,
// whether or not it was cut.
func TestOrdinaryOutputIsShownAsItWas(t *testing.T) {
	c := testClient(t)
	for name, text := range map[string]string{"short": "a\r\n\x1b[1mb\x00\n", "cut": "a\r\n" + strings.Repeat("x", limit.Max)} {
		kept := runAfterFetch(t, &Step{StepName: "s", Exec: c, ApplyCommand: printing(t, text)})
		if want := text[:min(len(text), limit.Max)]; !strings.Contains(kept["output"], "skipped     fetch\n"+want+"applied") {
			t.Errorf("%s: output of %d bytes is not what was printed", name, len(kept["output"]))
		}
	}
	step := direct{c, printing(t, "a\r\n\x1b[1mb\n") + " >&2; exit 3"}
	var got error
	runAfterFetch(t, keep{step, &got})
	if got == nil || !strings.HasSuffix(got.Error(), "exit status 3: a\r\n\x1b[1mb") {
		t.Errorf("error = %q", got)
	}
}

// keep is a step that keeps what its step's apply returned.
type keep struct {
	engine.Step
	err *error
}

func (k keep) Apply(ctx context.Context, env *engine.Env) error {
	*k.err = k.Step.Apply(ctx, env)
	return *k.err
}
