//go:build integration

package s3store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/lockleft"
	"github.com/PMGCorp/zoidberg/store"
)

// silentOn is a store's client that, once armed, leaves every request that
// matches unanswered until whoever made it gives up, and counts them. With land
// set the server gets the request all the same, and only its answer is lost.
type silentOn struct {
	armed atomic.Bool
	match func(*http.Request) bool
	land  bool
	tries atomic.Int32
}

func (s *silentOn) client() *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if !s.armed.Load() || !s.match(r) {
			return http.DefaultTransport.RoundTrip(r)
		}
		s.tries.Add(1)
		if s.land {
			sent := r.Clone(context.WithoutCancel(r.Context()))
			resp, err := http.DefaultTransport.RoundTrip(sent)
			if err != nil {
				return nil, err
			}
			resp.Body.Close()
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
}

func request(method, in string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		return r.Method == method && strings.Contains(r.URL.Path+"?"+r.URL.RawQuery, in)
	}
}

// silentStore is a store whose requests are given up after a second, with a
// history line in s/r/a, and a lease on it when leased.
func silentStore(t *testing.T, quiet *silentOn, leased bool) (store.Store, store.Dir, store.Lease) {
	t.Helper()
	SetRequestTimeout(t.Cleanup, time.Second)
	srv, bucket := setup(t)
	cfg := testConfig(srv.Endpoint, bucket)
	cfg.HTTPClient = quiet.client()
	st, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	d := st.Dir("s/r/a")
	ap, err := d.Audit().Appender(t.Context(), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if err := ap.Append([]byte(`{"run_id":"r1","n":1}`)); err != nil {
		t.Fatal(err)
	}
	if !leased {
		return st, d, nil
	}
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return st, d, l
}

// Every request to the store ends by itself on one that has gone silent, says
// how long it waited, and isn't tried again.
func TestEveryRequestEndsOnASilentStore(t *testing.T) {
	all := func([]byte) bool { return false }
	line := func(store.Line) bool { return true }
	for _, c := range []struct {
		name   string
		leased bool
		silent func(*http.Request) bool
		do     func(context.Context, store.Store, store.Dir, store.Lease) error
	}{
		{"Held", false, request("GET", "/lock"), func(ctx context.Context, _ store.Store, d store.Dir, _ store.Lease) error {
			return d.Held(ctx)
		}},
		{"LoadState", false, request("GET", "/state.json"), func(ctx context.Context, _ store.Store, d store.Dir, _ store.Lease) error {
			_, err := d.LoadState(ctx)
			return err
		}},
		{"SaveState", true, request("PUT", "/state.json"), func(ctx context.Context, _ store.Store, _ store.Dir, l store.Lease) error {
			return l.SaveState(ctx, []byte("x"))
		}},
		{"RemoveState", true, request("PUT", "/state.json"), func(ctx context.Context, _ store.Store, _ store.Dir, l store.Lease) error {
			return l.RemoveState(ctx)
		}},
		{"Read, the list", false, request("GET", "list-type"), func(ctx context.Context, _ store.Store, d store.Dir, _ store.Lease) error {
			return d.Audit().Read(ctx, line)
		}},
		{"Read, an object", false, request("GET", "/audit/"), func(ctx context.Context, _ store.Store, d store.Dir, _ store.Lease) error {
			return d.Audit().Read(ctx, line)
		}},
		{"ReadBackward", false, request("GET", "list-type"), func(ctx context.Context, _ store.Store, d store.Dir, _ store.Lease) error {
			return d.Audit().ReadBackward(ctx, line)
		}},
		{"RewriteAudit", true, request("GET", "/audit/"), func(ctx context.Context, _ store.Store, _ store.Dir, l store.Lease) error {
			_, err := l.RewriteAudit(ctx, all)
			return err
		}},
		{"Unlock", true, request("GET", "/lock"), func(ctx context.Context, _ store.Store, d store.Dir, _ store.Lease) error {
			_, err := d.(*dir).Unlock(ctx)
			return err
		}},
		{"Keys", false, request("GET", "list-type"), func(ctx context.Context, st store.Store, _ store.Dir, _ store.Lease) error {
			_, err := st.Keys(ctx, func(error) {})
			return err
		}},
		{"Keys, a folder below", false, func(r *http.Request) bool { return r.URL.Query().Get("prefix") == "team/state/s/" }, func(ctx context.Context, st store.Store, _ store.Dir, _ store.Lease) error {
			_, err := st.Keys(ctx, func(err error) { t.Error("warned and walked on:", err) })
			return err
		}},
		{"PutAnswer", false, request("PUT", "/k.json"), func(ctx context.Context, st store.Store, _ store.Dir, _ store.Lease) error {
			return st.(store.Answers).PutAnswer(ctx, "a/k.json", nil)
		}},
		{"GetAnswer", false, request("GET", "/k.json"), func(ctx context.Context, st store.Store, _ store.Dir, _ store.Lease) error {
			_, err := st.(store.Answers).GetAnswer(ctx, "a/k.json")
			return err
		}},
		{"DeleteAnswer", false, request("DELETE", "/k.json"), func(ctx context.Context, st store.Store, _ store.Dir, _ store.Lease) error {
			return st.(store.Answers).DeleteAnswer(ctx, "a/k.json")
		}},
		{"AnswerWriters", false, request("GET", "list-type"), func(ctx context.Context, st store.Store, _ store.Dir, _ store.Lease) error {
			_, err := st.(store.Answers).AnswerWriters(ctx)
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			quiet := &silentOn{match: c.silent}
			st, d, l := silentStore(t, quiet, c.leased)
			quiet.armed.Store(true)
			defer quiet.armed.Store(false)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			err := c.do(ctx, st, d, l)
			t.Log(err)
			if !errors.Is(err, store.ErrNotAnswering) || ctx.Err() != nil {
				t.Fatalf("%v, want store.ErrNotAnswering", err)
			}
			if !strings.Contains(err.Error(), "within 1s") {
				t.Errorf("doesn't say how long: %v", err)
			}
			if n := quiet.tries.Load(); n != 1 {
				t.Errorf("tried %d times", n)
			}
		})
	}
}

// An Unlock that can't read the state can't refuse the holder's writes, so it
// leaves the lock.
func TestUnlockLeavesTheLockItCannotFence(t *testing.T) {
	quiet := &silentOn{match: request("GET", "/state.json")}
	_, d, _ := silentStore(t, quiet, true)
	quiet.armed.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := d.(*dir).Unlock(ctx); !errors.Is(err, store.ErrNotAnswering) {
		t.Errorf("unlock: %v", err)
	}
	if err := d.Held(ctx); !errors.Is(err, store.ErrLocked) {
		t.Errorf("after it: %v, want the lock held", err)
	}
}

// A state write that was given up may have landed, or may land later: the
// lease's next write is not taken for another holder's doing.
func TestAWriteThatWasNotAnsweredKeepsTheLease(t *testing.T) {
	for _, silent := range []struct {
		name  string
		match func(*http.Request) bool
		land  bool
	}{
		{"the write landed", request("PUT", "/state.json"), true},
		// The write conflicts with the lease's own earlier one, and the read
		// that would tell goes unanswered.
		{"the read after it", request("GET", "/state.json"), false},
	} {
		t.Run(silent.name, func(t *testing.T) {
			quiet := &silentOn{match: silent.match, land: silent.land}
			_, d, l := silentStore(t, quiet, true)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			lease := l.(*lease)
			if silent.land {
				quiet.armed.Store(true)
				if err := l.SaveState(ctx, []byte("one")); !errors.Is(err, store.ErrNotAnswering) {
					t.Fatalf("first: %v", err)
				}
				quiet.armed.Store(false)
			} else {
				// As after a write that landed unanswered: the version the lease has
				// is not the state's.
				if _, err := lease.d.s.put(ctx, lease.d.stateKey(), wrapState(lease.token, []byte("one")), "", false); err != nil {
					t.Fatal(err)
				}
				quiet.armed.Store(true)
				if err := l.SaveState(ctx, []byte("two")); !errors.Is(err, store.ErrNotAnswering) {
					t.Fatalf("with the read silent: %v", err)
				}
				quiet.armed.Store(false)
			}
			if err := l.SaveState(ctx, []byte("two")); err != nil {
				t.Fatalf("next: %v", err)
			}
			if got, err := d.LoadState(ctx); err != nil || string(got) != "two" {
				t.Errorf("state %q, %v", got, err)
			}
			select {
			case <-l.Lost():
				t.Error("the lease was lost")
			default:
			}
			// Another lease's line is still another's.
			if _, err := lease.d.s.put(ctx, lease.d.stateKey(), wrapState("another", nil), "", false); err != nil {
				t.Fatal(err)
			}
			if err := l.SaveState(ctx, []byte("three")); !errors.Is(err, store.ErrLost) {
				t.Errorf("over another's state: %v", err)
			}
		})
	}
}

// A renewal that conflicts, and whose read that would tell why is not
// answered, says so: nothing has shown the lock to be another's.
func TestARenewalThatCannotTellKeepsTheLease(t *testing.T) {
	quiet := &silentOn{match: request("GET", "/lock")}
	_, _, l := silentStore(t, quiet, true)
	lease := l.(*lease)
	lease.stopRenewing() // the test makes the renewal itself
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// As after a renewal that landed unanswered: the lease's version is old.
	if _, err := lease.d.s.put(ctx, lease.d.lockKey(), []byte(`{}`), "", false); err != nil {
		t.Fatal(err)
	}
	quiet.armed.Store(true)
	err := lease.renewOnce(ctx)
	quiet.armed.Store(false)
	if !errors.Is(err, store.ErrNotAnswering) || isConflict(err) {
		t.Errorf("%v, want store.ErrNotAnswering and no conflict", err)
	}
}

// Close says that the lock may be left when it may, and nothing when it is
// gone or another's.
func TestCloseSaysWhenTheLockMayBeLeft(t *testing.T) {
	var answer atomic.Int32 // what a delete of the lock gets, 0 for the server's own
	quiet := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if code := int(answer.Load()); code != 0 && r.Method == http.MethodDelete {
			return storeAnswer(r, code, http.StatusText(code)), nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	for _, c := range []struct {
		name string
		lock string // what the lock object is by then, "" for the lease's own
		code int
		left bool
	}{
		{name: "released"},
		{name: "refused", code: http.StatusForbidden, left: true},
		{name: "already gone", code: http.StatusNotFound},
		{name: "another's", lock: `{"token":"another"}`},
		{name: "ours on a later version, as a late renewal leaves it", lock: "own"},
		{name: "the version changed and the delete refused", lock: "own", code: http.StatusForbidden, left: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, bucket := setup(t)
			cfg := testConfig(srv.Endpoint, bucket)
			cfg.HTTPClient = quiet
			answer.Store(0)
			st, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			l, err := st.Dir("s/r/a").Lock(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			lease := l.(*lease)
			lease.stopRenewing()
			if c.lock != "" {
				body := []byte(c.lock)
				if c.lock == "own" {
					body = []byte(`{"token":"` + lease.token + `","seq":99}`)
				}
				if _, err := lease.d.s.put(t.Context(), lease.d.lockKey(), body, "", false); err != nil {
					t.Fatal(err)
				}
			}
			answer.Store(int32(c.code))
			err = l.Close()
			answer.Store(0)
			if got := lockleft.Note(err) != ""; got != c.left {
				t.Errorf("may be left: %v, want %v: %v", got, c.left, err)
			}
			if !c.left && err != nil {
				t.Error(err)
			}
		})
	}
}

// A renewal gives the lease its time from when the write began: the store may
// have dated the lock then, however long the answer took.
func TestARenewalIsTimedFromItsStart(t *testing.T) {
	const slow = 600 * time.Millisecond
	var delay atomic.Bool
	srv, bucket := setup(t)
	cfg := testConfig(srv.Endpoint, bucket)
	cfg.TTL, cfg.Renew = 20*time.Second, 5*time.Second // none comes by itself
	cfg.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if delay.Load() {
			time.Sleep(slow) // the answer is slow to come
		}
		return resp, err
	})}
	st, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	lease := l.(*lease)
	lease.stopRenewing()
	delay.Store(true)
	start := time.Now()
	if err := lease.renewOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	delay.Store(false)
	mono, wall := lease.deadline()
	for _, end := range []time.Time{mono, wall} {
		if got := end.Sub(start); got > lease.margin()+slow/2 {
			t.Errorf("trusted until %v after the write began, want %v", got, lease.margin())
		}
	}
}

// A machine that slept finds its lease over by the wall clock, though the
// other clock, which stood still, says there is time left.
func TestALeaseEndsByTheWallClockToo(t *testing.T) {
	l := &lease{d: &dir{s: &s3Store{}}, lost: make(chan struct{})}
	l.monoEnd, l.wallEnd = time.Now().Add(time.Hour), time.Now().Round(0).Add(-time.Second)
	if err := l.check(); !errors.Is(err, store.ErrLost) {
		t.Errorf("%v, want store.ErrLost", err)
	}
}

// The write that goes over the lease's own unanswered one is made on the version
// read: a state that was fenced since the read stays.
func TestAFenceAfterTheReadIsNotWrittenOver(t *testing.T) {
	SetRequestTimeout(t.Cleanup, time.Second)
	srv, bucket := setup(t)
	other := machine(t, srv, bucket, "bob").Dir("s/r/a").(*dir)
	var armed atomic.Bool
	var reads atomic.Int32
	cfg := testConfig(srv.Endpoint, bucket)
	cfg.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		// The first read is putOwn's, the second is write's own.
		if err != nil || !armed.Load() || !request("GET", "/state.json")(r) || reads.Add(1) != 2 {
			return resp, err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(data))
		if _, uerr := other.Unlock(context.WithoutCancel(r.Context())); uerr != nil {
			t.Error(uerr)
		}
		return resp, err
	})}
	st, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// As after a write that landed unanswered: the version the lease has is not
	// the state's.
	lease := l.(*lease)
	if _, err := lease.d.s.put(t.Context(), lease.d.stateKey(), wrapState(lease.token, []byte("one")), "", false); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	err = l.SaveState(t.Context(), []byte("two"))
	armed.Store(false)
	if !errors.Is(err, store.ErrLost) {
		t.Errorf("%v, want store.ErrLost", err)
	}
	if got, err := other.LoadState(t.Context()); err != nil || string(got) != "one" {
		t.Errorf("state %q, %v: the fence was written over", got, err)
	}
}

// A delete that runs out of the time Close gives it may have left the lock.
func TestCloseThatRunsOutOfTimeSaysTheLockMayBeLeft(t *testing.T) {
	quiet := &silentOn{match: request("DELETE", "/lock")}
	_, _, l := silentStore(t, quiet, true)
	SetFailureTimeouts(t.Cleanup, time.Minute, 300*time.Millisecond)
	quiet.armed.Store(true)
	err := l.Close()
	quiet.armed.Store(false)
	if lockleft.Note(err) == "" {
		t.Errorf("%v, want a note that the lock may be left", err)
	}
}
