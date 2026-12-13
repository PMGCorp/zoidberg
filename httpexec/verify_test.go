package httpexec

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// A provider that answers 201 and makes nothing is caught by the check that
// follows the apply.
func TestVerifyAnOkThatDidNothingFails(t *testing.T) {
	api := &Fake{Func: func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return Response(404, ""), nil
		}
		return Response(201, `{"ok":true}`), nil
	}}
	s := &Step{StepName: "x", CheckRequest: Request{URL: ticketsAPI + "/x"}, ApplyRequest: Request{Method: "POST", URL: ticketsAPI + "/x"}, Exec: api}
	err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{Out: io.Discard})
	if se, ok := errors.AsType[*engine.StepError](err); !ok || se.Phase != "verify" || !strings.Contains(err.Error(), "applied, but its check still says not done") {
		t.Fatalf("err = %v", err)
	}
	if n := len(api.Requests()); n != 3 {
		t.Errorf("%d requests, want the check, the apply and the check again", n)
	}
}

// The check after the apply also saves CheckOutputs, so a part missing from its
// answer fails the step, naming the output.
func TestVerifyACheckOutputMissingAfterTheApplyFails(t *testing.T) {
	created := false
	api := &Fake{Func: func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			created = true
			return Response(201, `{"data":{"key":"OPS-7"}}`), nil
		}
		if !created {
			return Response(404, ""), nil
		}
		return Response(200, `{"items":[]}`), nil // found, but without the key
	}}
	s := &Step{
		StepName:     "x",
		CheckRequest: Request{URL: ticketsAPI + "/x"},
		CheckOutputs: []Output{{Key: "key", JSON: "/items/0/key"}},
		ApplyRequest: Request{Method: "POST", URL: ticketsAPI + "/x"},
		Outputs:      []Output{{Key: "key", JSON: "/data/key"}},
		Exec:         api,
	}
	err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{Out: io.Discard})
	if se, ok := errors.AsType[*engine.StepError](err); !ok || se.Phase != "verify" || !strings.Contains(err.Error(), `"key"`) {
		t.Fatalf("err = %v, want a verify failure naming the output", err)
	}
}
