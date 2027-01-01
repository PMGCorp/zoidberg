//go:build integration

package s3store_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/s3store"
)

// A revert looks at the other runs again once it holds its locks. A store that
// stops answering there is the reason it gives, whether its lock lapses first or
// not. A lock that is lost while the store answers is still a lost lock.
func TestAStoreThatStopsDuringTheSecondLook(t *testing.T) {
	for _, c := range []struct {
		name    string
		request time.Duration // the limit of one request; the lease is safe for a second
		stops   bool          // the store stops answering, not only the renewals
	}{
		{"the lease lapses first", 3 * time.Second, true},
		{"the request ends first", 500 * time.Millisecond, true},
		{"only the lock is lost", 10 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sh := newShared(t, `{"prod": {}}`)
			sh.tool.touches = true
			alice := sh.machine("alice")
			alice.mustRun("--target", "prod", "s", "r", "ship")
			id := strings.Fields(strings.Split(alice.mustRun("runs"), "\n")[1])[8]

			s3store.SetTimings(t.Cleanup, 2*time.Second, 200*time.Millisecond, 200*time.Millisecond)
			s3store.SetRequestTimeout(t.Cleanup, c.request)
			var silent, armed, looked atomic.Bool
			s3store.SetHTTPClient(t.Cleanup, s3store.Requests(func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
				touch := strings.Contains(r.URL.Path, "_touch")
				// The second look lists the folders.
				if armed.Load() && r.URL.Query().Has("delimiter") && looked.CompareAndSwap(false, true) {
					if c.stops {
						silent.Store(true)
					} else {
						time.Sleep(2 * time.Second) // until the things' lock has lapsed
					}
				}
				if silent.Load() || looked.Load() && !c.stops && touch && s3store.IsLockRequest(r, http.MethodPut) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				resp, err := send()
				if !touch && s3store.IsLockRequest(r, http.MethodPut) {
					armed.Store(true)
				}
				return resp, err
			}))
			out, errOut, err := alice.run("--target", "prod", "s", "r", "ship", "--revert", id, "--yes")
			said := out + errOut
			if err != nil {
				said += err.Error()
			}
			if !looked.Load() {
				t.Fatalf("the second look was never reached: %s", said)
			}
			want, code := []string{"the store didn't answer", "nothing was applied", "lock may be left: it lapses by itself after"}, cli.ExitFailed
			if !c.stops {
				want, code = []string{"the lock was lost"}, cli.ExitLocked
			}
			if exitCode(err) != code {
				t.Errorf("exit %d, not %d: %s", exitCode(err), code, said)
			}
			for _, w := range want {
				if !strings.Contains(said, w) {
					t.Errorf("no %q in: %s", w, said)
				}
			}
			if c.stops && strings.Contains(err.Error(), "lock was lost") {
				t.Errorf("the reason is the store: %v", err)
			}
			if strings.Contains(out, "reverted") {
				t.Errorf("something was applied: %s", out)
			}
		})
	}
}
