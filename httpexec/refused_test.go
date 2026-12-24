package httpexec

import (
	"io"
	"net/http"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/secret"
)

// A secret of only white space is looked for as it is: written escaped it is a
// + or %20, which ordinary values hold. Control characters in a value that
// holds no secret don't make it one.
func TestAnOrdinaryOutputIsSavedAsAnswered(t *testing.T) {
	const want = "a+b%20c\\n\x1b[31md"
	for _, hidden := range []string{" ", "\n", "\r\n", "  \t ", "tok-4f9a2c7e\n"} {
		s := &Step{
			StepName:     "x",
			ApplyRequest: Request{Method: http.MethodPost, URL: "http://api.example/x", SecretHeaders: []SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:K"}}},
			Outputs:      []Output{{Key: "k", JSON: "/k"}},
			Secrets:      secret.Fake{"env:K": hidden},
			Exec: &Fake{Func: func(*http.Request) (*http.Response, error) {
				return Response(http.StatusOK, `{"k":"a+b%20c\\n\u001b[31md"}`), nil
			}},
		}
		env := &engine.Env{Out: io.Discard}
		if err := s.Apply(t.Context(), env); err != nil {
			t.Errorf("secret %q: %v", hidden, err)
			continue
		}
		var got string
		for _, kv := range env.Outputs() {
			got = kv["k"]
		}
		if got != want {
			t.Errorf("secret %q: output = %q, want %q", hidden, got, want)
		}
	}
}
