package httpexec

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/cred"
)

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

// runAfterFetch runs step after one that got a credential holding value, and
// returns the error and what the run keeps and shows.
func runAfterFetch(t *testing.T, value string, step *Step) map[string]string {
	t.Helper()
	dir := t.TempDir()
	state, history := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	r := &engine.Runner{Steps: []engine.Step{fetch{value}, step}, StatePath: state, AuditPath: history}
	var out strings.Builder
	err := r.Run(t.Context(), &engine.Env{Out: &out})
	if err == nil {
		t.Fatal("want the run to fail")
	}
	kept := map[string]string{"error": err.Error(), "output": out.String()}
	for name, path := range map[string]string{"state": state, "history": history} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		kept[name] = string(data)
	}
	return kept
}

// The part kept of a server's answer may end inside a credential that another
// step got and this request didn't send.
func TestAnErrorShowsNoPartOfAnotherStepsCredential(t *testing.T) {
	const value = "ψωξζλθβγδηκμπρστυφ"
	for into := 1; into < len(value); into++ {
		fake := &Fake{Func: func(*http.Request) (*http.Response, error) {
			return Response(http.StatusInternalServerError, strings.Repeat("x", 512-into)+value), nil
		}}
		step := &Step{StepName: "s", Exec: fake, ApplyRequest: Request{Method: http.MethodPost, URL: "http://api.example/x"}}
		for where, text := range runAfterFetch(t, value, step) {
			if i := strings.IndexAny(text, value); i >= 0 {
				t.Fatalf("cut %d bytes in: the %s shows part of the value: %q", into, where, text[i:min(len(text), i+60)])
			}
		}
	}
}

// engineCred is a step that gets a credential with secret fields and ones that
// only say what it is for.
type engineCred struct{}

func (engineCred) Name() string { return "fetch" }
func (engineCred) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	_, err := cred.From(ctx).Get(ctx, "aws/sts/app", func(context.Context) (*cred.Cred, error) {
		return &cred.Cred{ID: "lease-1", Expires: time.Now().Add(time.Hour),
			Data: []byte(`{"password":"pw-7Hq2mZ91","security_token":"st-4Lx8vB03",` +
				`"arn":"arn:aws:sts::123456789012:assumed-role/app","service_account_namespace":"production","token_ttl":3599}`),
			Revoke: func(context.Context) error { return nil }}, nil
	})
	return true, err
}
func (engineCred) Apply(context.Context, *engine.Env) error { return nil }

// answering is a step whose response holds value under /id, saved as an output.
func answering(value string) *Step {
	fake := &Fake{Func: func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		return Response(http.StatusOK, `{"id":"`+value+`"}`), nil
	}}
	return &Step{StepName: "s", Exec: fake, ApplyRequest: Request{Method: http.MethodPost, URL: "http://api.example/x"},
		Outputs: []Output{{Key: "id", JSON: "/id"}}}
}

func TestAnOutputHoldingAnotherStepsCredentialIsRefused(t *testing.T) {
	for _, value := range []string{"pw-7Hq2mZ91", "st-4Lx8vB03"} {
		dir := t.TempDir()
		state, history := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
		r := &engine.Runner{Steps: []engine.Step{engineCred{}, answering(value)}, StatePath: state, AuditPath: history}
		var out strings.Builder
		err := r.Run(t.Context(), &engine.Env{Out: &out})
		if err == nil || !strings.Contains(err.Error(), `output "id"`) || !strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", value, err)
			continue
		}
		for _, path := range []string{state, history} {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if strings.Contains(string(data), value) {
				t.Errorf("%s holds the value: %s", filepath.Base(path), data)
			}
		}
		if text := err.Error() + out.String(); strings.Contains(text, value) {
			t.Errorf("shown: %s", text)
		}
	}
}

// reader is a step that keeps the output id of step s.
type reader struct{ got *string }

func (reader) Name() string { return "read" }
func (r reader) Check(_ context.Context, env *engine.Env) (bool, error) {
	*r.got, _ = env.Output("s", "id")
	return true, nil
}
func (reader) Apply(context.Context, *engine.Env) error { return nil }

// What a credential says about itself is no secret: an output may hold it.
func TestAnOutputHoldingAnotherStepsRoleOrNamespaceIsSaved(t *testing.T) {
	for _, value := range []string{"arn:aws:sts::123456789012:assumed-role/app", "production", "3599"} {
		var got string
		r := &engine.Runner{Steps: []engine.Step{engineCred{}, answering(value), reader{&got}},
			StatePath: filepath.Join(t.TempDir(), "state.json")}
		if err := r.Run(t.Context(), &engine.Env{Out: io.Discard}); err != nil {
			t.Errorf("%s: %v", value, err)
		} else if got != value {
			t.Errorf("output = %q, want %q", got, value)
		}
	}
}
