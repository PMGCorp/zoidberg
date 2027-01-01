//go:build integration

package s3store_test

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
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
		only    bool          // the second look isn't answered, everything else is
	}{
		{"the lease lapses first", 3 * time.Second, true, false},
		{"the request ends first", 500 * time.Millisecond, true, false},
		{"only the lock is lost", 10 * time.Second, false, false},
		{"only the second look isn't answered", 500 * time.Millisecond, false, true},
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
					} else if !c.only {
						time.Sleep(2 * time.Second) // until the things' lock has lapsed
					}
				}
				if silent.Load() || c.only && looked.Load() && r.URL.Query().Has("delimiter") ||
					looked.Load() && !c.stops && !c.only && touch && s3store.IsLockRequest(r, http.MethodPut) {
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
			switch {
			case c.only:
				want = []string{"the store didn't answer", "nothing was applied"}
				if strings.Contains(said, "may be left") {
					t.Errorf("the lock was let go: %s", said)
				}
				if left := lockObjects(t, filepath.Join(sh.srv.Dir(), sh.bucket)); len(left) != 0 {
					t.Errorf("lock objects left: %v", left)
				}
			case !c.stops:
				want, code = []string{"the lock was lost"}, cli.ExitLocked
				// The lock is gone, not the state of the earlier run.
				if strings.Contains(said, "couldn't be read") {
					t.Errorf("a warning about a state that can be read: %s", said)
				}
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

// lockObjects are the lock objects under dir, a bucket of the local server.
func lockObjects(t *testing.T, dir string) (found []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Name() == "lock" {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// A run unlocked while it saves its state can hear of it first from the lock of
// a thing it holds: its line in the history gives the same reason it prints.
func TestTheHistoryOfAWriteCutOffByALostLock(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	sh.tool.touches = true
	alice := sh.machine("alice")
	s3store.SetTimings(t.Cleanup, 2*time.Second, 200*time.Millisecond, 200*time.Millisecond)
	s3store.SetRequestTimeout(t.Cleanup, 10*time.Second)
	var saving atomic.Bool
	var writes atomic.Int32
	s3store.SetHTTPClient(t.Cleanup, s3store.Requests(func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
		// The writes of the state are the take's, the run's first and step a's.
		// From there the thing's lock isn't renewed, and the write waits.
		// A thing's lock has a state.json too, which isn't the run's.
		state := r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/state.json") && !strings.Contains(r.URL.Path, "_touch")
		if state && writes.Add(1) == 3 {
			saving.Store(true)
		} else if !saving.Load() || !strings.Contains(r.URL.Path, "_touch") || !s3store.IsLockRequest(r, http.MethodPut) {
			return send()
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}))
	_, _, err := alice.run("--target", "prod", "s", "r", "ship")
	if exitCode(err) != cli.ExitLocked || !strings.Contains(fmt.Sprint(err), "the lock was lost") {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	id := strings.Fields(strings.Split(alice.mustRun("runs"), "\n")[1])[8]
	line := alice.mustRun("runs", "show", id, "--output", "json")
	if !strings.Contains(line, "the lock was lost") || strings.Contains(line, "context canceled") {
		t.Errorf("the history: %s", line)
	}
}

// An --unlock that doesn't know whether it cut the run off has a line in the
// history all the same.
func TestTheHistoryOfAnUnlockThatMayHaveCutARunOff(t *testing.T) {
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("answered=%t", answered), func(t *testing.T) {
			sh := newShared(t, `{"prod": {}}`)
			alice, bob := sh.machine("alice"), sh.machine("bob")
			s3store.SetRequestTimeout(t.Cleanup, 500*time.Millisecond)
			var unlocking, did atomic.Bool
			s3store.SetHTTPClient(t.Cleanup, s3store.Requests(func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
				if !unlocking.Load() || r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/state.json") {
					return send()
				}
				if did.CompareAndSwap(false, true) {
					if resp, err := send(); err == nil {
						resp.Body.Close()
					}
				}
				if answered {
					return &http.Response{StatusCode: http.StatusInternalServerError, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
						Header: http.Header{}, Body: http.NoBody, Request: r}, nil
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			}))
			var err error
			sh.tool.b.block = func(context.Context) error {
				unlocking.Store(true)
				_, _, err = bob.run("--target", "prod", "s", "r", "ship", "--unlock", "--reason", "CHG-1 gone")
				unlocking.Store(false)
				return nil
			}
			alice.run("--target", "prod", "s", "r", "ship")
			if err == nil || !strings.Contains(err.Error(), "can still save isn't known") {
				t.Fatalf("unlock: %v", err)
			}
			if runs := bob.mustRun("runs"); !strings.Contains(runs, "unlocked") {
				t.Errorf("no line of the unlock:\n%s", runs)
			}
		})
	}
}
