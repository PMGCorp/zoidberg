package script

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/cred"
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
