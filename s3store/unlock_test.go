//go:build integration

package s3store_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/s3store"
)

// renewedBeforeDelete is a client that holds back a delete of a lock until its
// holder has renewed it, so that the version the delete was made on is gone.
// hold says which: it is given the object's path and how many deletes of it
// went before.
func renewedBeforeDelete(t *testing.T, hold func(path string, before int) bool) *http.Client {
	var mu sync.Mutex
	deletes, writes := map[string]int{}, map[string]int{}
	return s3store.Requests(func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
		path := r.URL.Path
		if s3store.IsLockRequest(r, http.MethodDelete) {
			mu.Lock()
			held, was := hold(path, deletes[path]), writes[path]
			deletes[path]++
			mu.Unlock()
			for end := time.Now().Add(20 * time.Second); held; time.Sleep(5 * time.Millisecond) {
				mu.Lock()
				held = writes[path] == was
				mu.Unlock()
				if held && time.Now().After(end) {
					t.Errorf("the holder of %s never renewed", path)
					break
				}
			}
		}
		resp, err := send()
		if err == nil && resp.StatusCode == http.StatusOK && s3store.IsLockRequest(r, http.MethodPut) {
			mu.Lock()
			writes[path]++
			mu.Unlock()
		}
		return resp, err
	})
}

// A run that renews its locks while they are being unlocked is still that run:
// both go, its own and the thing's. One that renews every time ends the unlock
// all the same, and what was done to the run is said and recorded.
func TestUnlockOfARenewingRun(t *testing.T) {
	isThing := func(path string) bool { return strings.Contains(path, "_touch") }
	for name, tc := range map[string]struct {
		hold func(path string, before int) bool
		says []string // in the output, or in the error of an unlock that fails
		note string   // in the history's line
		left bool     // the run's own lock is left
	}{
		"once": {
			hold: func(_ string, before int) bool { return before < 1 },
			says: []string{"unlocked s r ship on prod: it was held by alice@", "; unlocked database on prod too"},
			note: "broke the lock held by alice@",
		},
		"three times": {
			hold: func(_ string, before int) bool { return before < 3 },
			says: []string{"unlocked s r ship on prod: it was held by alice@", "; unlocked database on prod too"},
			note: "also of database on prod",
		},
		"every time": {
			hold: func(path string, _ int) bool { return !isThing(path) },
			says: []string{"changed each time it was being unlocked; unlock again", "the run of alice@", "can't save any more"},
			note: "did not finish unlocking the lock held by alice@",
			left: true,
		},
		"a thing's, every time": {
			hold: func(path string, _ int) bool { return isThing(path) },
			says: []string{"unlock database on prod: ", "changed each time", "can't save any more"},
			note: "did not finish unlocking the lock of database on prod held by alice@",
		},
	} {
		t.Run(name, func(t *testing.T) {
			sh := newShared(t, `{"prod": {}}`)
			sh.tool.touches = true
			s3store.SetTimings(t.Cleanup, 10*time.Second, 200*time.Millisecond, time.Second)
			s3store.SetHTTPClient(t.Cleanup, renewedBeforeDelete(t, tc.hold))
			alice, bob := sh.machine("alice"), sh.machine("bob")
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			sh.tool.c.block = func(context.Context) error {
				close(started)
				<-release
				return nil
			}
			var aliceErr error
			go func() {
				defer close(done)
				_, _, aliceErr = alice.run("--target", "prod", "s", "r", "ship")
			}()
			select {
			case <-started:
			case <-done:
				t.Fatalf("alice's run never reached its step: %v", aliceErr)
			}
			out, _, err := bob.run("--target", "prod", "s", "r", "ship", "--unlock", "--reason", "stuck")
			close(release)
			<-done
			said := out
			if strings.Contains(tc.note, "did not finish") {
				if cli.ExitCode(err) != cli.ExitFailed {
					t.Fatalf("unlock: exit %d, %v\n%s", cli.ExitCode(err), err, out)
				}
				said = err.Error()
			} else if err != nil {
				t.Fatalf("unlock: %v\n%s", err, out)
			}
			for _, want := range tc.says {
				if !strings.Contains(said, want) {
					t.Errorf("the unlock didn't say %q:\n%s", want, said)
				}
			}
			if !errors.Is(aliceErr, engine.ErrLockLost) {
				t.Errorf("alice: %v", aliceErr)
			}
			if note := strings.Join(sh.unlocks(bob), "\n"); !strings.Contains(note, tc.note) {
				t.Errorf("the history says %q, want %q", note, tc.note)
			}
			sh.tool.c.block = nil
			s3store.SetHTTPClient(t.Cleanup, nil)
			out, _, err = bob.run("--target", "prod", "s", "r", "ship")
			if tc.left && cli.ExitCode(err) != cli.ExitLocked || !tc.left && !strings.Contains(name, "thing") && err != nil {
				t.Errorf("the next run: exit %d, %v\n%s", cli.ExitCode(err), err, out)
			}
		})
	}
}

// unlocks is what the history's lines for broken locks say was done, as m
// reads it.
func (sh *shared) unlocks(m *machine) []string {
	sh.t.Helper()
	var said []string
	for line := range strings.Lines(m.mustRun("runs")) {
		// date, time, the action's three words, target, result, user, run
		f := strings.Fields(line)
		if len(f) < 9 || f[6] != "unlocked" {
			continue
		}
		var run struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(m.mustRun("runs", "show", f[8], "--output", "json")), &run); err != nil {
			sh.t.Fatal(err)
		}
		said = append(said, run.Error)
	}
	return said
}
