package cred

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// An output is refused from MinSecret bytes on.
func TestRunSecretsStartAtMinSecret(t *testing.T) {
	set := NewSet(Hooks{})
	ctx := With(t.Context(), set)
	short, long := strings.Repeat("s", MinSecret-1), "8-bytes!"
	_, err := set.Get(ctx, "a", func(context.Context) (*Cred, error) {
		return &Cred{Data: []byte(`{"token":"` + short + `","password":"` + long + `"}`)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := RunSecrets(ctx); !slices.Equal(got, []string{long}) {
		t.Errorf("RunSecrets = %q, want %q", got, long)
	}
}
