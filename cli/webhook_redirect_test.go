package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A webhook that answers with a redirect has the message only when the redirect
// is a 307 or 308 on the same host, which is followed with it. Every other one
// warns, without the webhook's address. A 300 or 304 is not called a redirect.
func TestWebhookRedirects(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, reasonTargets)

	var mu sync.Mutex
	var arrived []string
	receive := func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		arrived = append(arrived, fmt.Sprintf("%s message=%t", r.Method, len(body) > 0))
	}
	other := httptest.NewServer(http.HandlerFunc(receive))
	defer other.Close()

	for _, code := range []int{300, 301, 302, 303, 304, 307, 308} {
		for name, to := range map[string]string{
			"same host":    "/moved/s3cr3t-path",
			"other host":   other.URL + "/moved/s3cr3t-path",
			"bad Location": "http://[s3cr3t-path",
		} {
			hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/moved/") {
					receive(w, r)
					return
				}
				w.Header().Set("Location", to)
				w.WriteHeader(code)
			}))
			t.Setenv("TEST_RUN_WEBHOOK", hook.URL+"/hooks/s3cr3t-path")
			mu.Lock()
			arrived = nil
			mu.Unlock()
			rt := newReasonTool()
			_, errOut, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--yes", "--reason", "r")
			hook.Close()
			if err != nil || rt.second.applies != 1 {
				t.Errorf("%d %s: the run failed: %v", code, name, err)
			}

			mu.Lock()
			got := slices.Clone(arrived)
			mu.Unlock()
			followed := name == "same host" && (code == 307 || code == 308)
			var want []string
			if followed {
				want = []string{"POST message=true", "POST message=true"} // the start and the end
			}
			if !slices.Equal(got, want) {
				t.Errorf("%d %s: arrived %q, want %q", code, name, got, want)
			}
			if followed {
				if strings.Contains(errOut, "warning") {
					t.Errorf("%d %s: a warning for a delivered message:\n%s", code, name, errOut)
				}
				continue
			}
			for _, event := range []string{"start", "end"} {
				if !strings.Contains(errOut, "didn't get the "+event+" message: ") {
					t.Errorf("%d %s: no warning for the %s message:\n%s", code, name, event, errOut)
				}
			}
			if code != 300 && code != 304 && !strings.Contains(errOut, "redirect") {
				t.Errorf("%d %s: not called a redirect:\n%s", code, name, errOut)
			}
			if status := fmt.Sprintf("%d %s", code, http.StatusText(code)); (code == 300 || code == 304) &&
				(!strings.Contains(errOut, "message: "+status+";") || strings.Contains(errOut, "redirect")) {
				t.Errorf("%d %s: want the status alone:\n%s", code, name, errOut)
			}
			for _, secret := range []string{"s3cr3t", "/hooks", "/moved", "127.0.0.1"} {
				if strings.Contains(errOut, secret) {
					t.Errorf("%d %s: the warning has %q:\n%s", code, name, secret, errOut)
				}
			}
		}
	}
}
