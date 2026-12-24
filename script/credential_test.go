package script

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/cred"
	"github.com/PMGCorp/zoidberg/shell"
)

// leased resolves every reference to its value, as a credential made for the
// run.
type leased string

func (v leased) Resolve(ctx context.Context, _ string) (string, error) {
	data, err := json.Marshal(map[string]string{"private_key": string(v)})
	if err != nil {
		return "", err
	}
	_, err = cred.From(ctx).Get(ctx, "ssh/creds/app", func(context.Context) (*cred.Cred, error) {
		return &cred.Cred{ID: "lease-1", Data: data, Expires: time.Now().Add(time.Hour),
			Revoke: func(context.Context) error { return errors.ErrUnsupported }}, nil
	})
	return string(v), err
}

// $(...) drops the value's last newline, and the end of stderr that the error
// keeps starts inside it.
func TestAScriptsErrorShowsNoPartOfATrimmedCredential(t *testing.T) {
	value := strings.Repeat("ψωξζλθβγδηκμπρστυφ\n", 50)
	path := writeScript(t, `printf '%s' "$(printenv KEY)" >&2
printf '%3000s' | tr ' ' y >&2
exit 3
`)
	s := &Step{StepName: "s", Path: path, Secrets: map[string]string{"KEY": "vault-lease:ssh/creds/app#private_key"}, Resolver: leased(value)}
	out, err := run(t, nil, s)
	if err == nil {
		t.Fatal("want the script's error")
	}
	for name, text := range map[string]string{"error": err.Error(), "output": out} {
		if i := strings.IndexAny(text, "ψωξζλθβγδηκμπρστυφ"); i >= 0 {
			t.Errorf("%s shows part of the value: %q", name, text[i:min(len(text), i+80)])
		}
	}
}

// fetch is a step that only gets a credential made for the run, as a step
// other than the one under test does.
type fetch struct{ value string }

func (fetch) Name() string { return "fetch" }
func (f fetch) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	_, err := leased(f.value).Resolve(ctx, "")
	return true, err
}
func (fetch) Apply(context.Context, *engine.Env) error { return nil }

// failing is a script that ends with a failure and this on stderr.
type failing struct {
	shell.EnvRunner
	stderr string
}

func (f failing) RunEnv(context.Context, []string, string, ...string) ([]byte, []byte, error) {
	return nil, []byte(f.stderr), &shell.ExitError{Code: 3}
}

// The end of stderr that the error keeps may start inside a credential that
// another step got.
func TestAScriptsErrorShowsNoPartOfAnotherStepsCredential(t *testing.T) {
	const value = "ψωξζλθβγδηκμπρστυφ"
	for into := 1; into < len(value); into++ {
		script := failing{stderr: value + strings.Repeat("y", maxErrorText-len(value)+into)}
		kept, err := runKept(t, fetch{value}, &Step{StepName: "s", Path: "s.sh", Exec: script})
		if err == nil {
			t.Fatal("want the script's error")
		}
		for where, text := range kept {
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

func TestAnOutputHoldingAnotherStepsCredentialIsRefused(t *testing.T) {
	for _, value := range []string{"pw-7Hq2mZ91", "st-4Lx8vB03"} {
		path := writeScript(t, `echo "k=`+value+`" >> "$ZOIDBERG_OUTPUT_FILE"
`)
		kept, err := runKept(t, engineCred{}, &Step{StepName: "s", Path: path})
		if err == nil || !strings.Contains(err.Error(), `output "k" holds a secret`) {
			t.Errorf("%s: err = %v", value, err)
		}
		for where, text := range kept {
			if strings.Contains(text, value) {
				t.Errorf("the %s holds the value: %s", where, text)
			}
		}
	}
}

// reader is a step that keeps the output k of step s.
type reader struct{ got *string }

func (reader) Name() string { return "read" }
func (r reader) Check(_ context.Context, env *engine.Env) (bool, error) {
	*r.got, _ = env.Output("s", "k")
	return true, nil
}
func (reader) Apply(context.Context, *engine.Env) error { return nil }

// What a credential says about itself is no secret: an output may hold it.
func TestAnOutputHoldingAnotherStepsRoleOrNamespaceIsSaved(t *testing.T) {
	for _, value := range []string{"arn:aws:sts::123456789012:assumed-role/app", "production", "3599"} {
		path := writeScript(t, `echo "k=`+value+`" >> "$ZOIDBERG_OUTPUT_FILE"
`)
		var got string
		if _, err := runKept(t, engineCred{}, &Step{StepName: "s", Path: path}, reader{&got}); err != nil {
			t.Errorf("%s: %v", value, err)
		} else if got != value {
			t.Errorf("output = %q, want %q", got, value)
		}
	}
}
