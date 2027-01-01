//go:build integration

package s3store

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/store"
)

// A take that is answered after another run has taken the lapsed lock over
// leaves that run's lease and state alone. No request of it has run into its
// time limit, as on a machine that slept: the timers stood still.
func TestALateTakeLeavesTheNextHolderAlone(t *testing.T) {
	t.Parallel()
	for _, late := range []string{"/lock", "/state.json"} {
		t.Run(strings.TrimPrefix(late, "/"), func(t *testing.T) {
			t.Parallel()
			srv, bucket := setup(t)
			bst := opened(t, roomy(srv.Endpoint, bucket))
			c := testConfig(srv.Endpoint, bucket)
			// Long enough that the late take gets as far as the request that is
			// to be late.
			c.TTL = 6 * time.Second
			var start time.Time
			var b store.Lease
			// takeOver is the other run, once the lock has lapsed and the take
			// is too old to be trusted.
			takeOver := func() {
				age(t, srv, bucket, bst.Dir("s/r/a"))
				time.Sleep(time.Until(start.Add(c.TTL/2 + 100*time.Millisecond)))
				l, err := bst.Dir("s/r/a").Lock(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				if err := l.SaveState(t.Context(), []byte("one")); err != nil {
					t.Error(err)
				}
				b = l
			}
			c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				if late == "/state.json" && b == nil && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, late) {
					takeOver()
				}
				return http.DefaultTransport.RoundTrip(r)
			})}
			st, err := New(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			a := st.Dir("s/r/a").(*dir)
			rec := lockRecord{Who: a.s.who, Token: token()}
			body, _ := json.Marshal(rec)
			start = time.Now()
			etag, err := a.s.putOwn(t.Context(), a.lockKey(), body, "", true)
			if err != nil {
				t.Fatal(err)
			}
			if late == "/lock" {
				takeOver()
			}
			if l, err := a.acquired(t.Context(), t.Context(), rec, etag, start); err == nil {
				l.Close()
				t.Error("the late take was taken")
			} else if !errors.Is(err, store.ErrLost) {
				t.Error(err)
			}
			if b == nil {
				t.Fatal("the other run never took the lock")
			}
			defer b.Close()
			if err := b.SaveState(t.Context(), []byte("two")); err != nil {
				t.Errorf("the other holder was thrown out: %v", err)
			}
		})
	}
}

// Lock ends by itself on a store that never answers one of its requests, says
// that the store didn't answer, and says that the lock may be left when it may.
func TestLockEndsOnASilentStore(t *testing.T) {
	old := failedTimeout
	failedTimeout = 500 * time.Millisecond
	t.Cleanup(func() { failedTimeout = old })
	// silent leaves a request unanswered until whoever made it gives up.
	silent := func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	for _, c := range []struct {
		name   string
		holds  bool // another run holds the lock
		silent func(method, path string) bool
		left   bool
	}{
		{"the write of the lock", false, func(m, p string) bool { return m == http.MethodPut && strings.HasSuffix(p, "/lock") }, true},
		{"the write of a held lock", true, func(m, p string) bool { return m == http.MethodPut && strings.HasSuffix(p, "/lock") }, false},
		{"the read of a held lock", true, func(m, p string) bool { return m == http.MethodGet && strings.HasSuffix(p, "/lock") }, true},
		{"the read of the state", false, func(m, p string) bool { return m == http.MethodGet && strings.HasSuffix(p, "/state.json") }, false},
		{"the write of the state", false, func(m, p string) bool { return m == http.MethodPut && strings.HasSuffix(p, "/state.json") }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, bucket := setup(t)
			if c.holds {
				l, err := machine(t, srv, bucket, "b").Dir("s/r/a").Lock(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
			}
			cfg := testConfig(srv.Endpoint, bucket)
			cfg.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				if c.silent(r.Method, r.URL.Path) {
					return silent(r)
				}
				return http.DefaultTransport.RoundTrip(r)
			})}
			st, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			start := time.Now()
			_, err = st.Dir("s/r/a").Lock(ctx)
			took := time.Since(start)
			t.Log(took.Round(10*time.Millisecond), err)
			if !errors.Is(err, store.ErrNotAnswering) || ctx.Err() != nil {
				t.Fatalf("after %v: %v, want store.ErrNotAnswering", took, err)
			}
			if took > testTTL/2+3*time.Second {
				t.Errorf("took %v", took)
			}
			if got := strings.Contains(err.Error(), "may be left"); got != c.left {
				t.Errorf("says it may be left: %v, want %v: %v", got, c.left, err)
			}
		})
	}
}

// A take that used up most of the time a lease is trusted for keeps its lock,
// and one whose lock then can't be renewed is refused before the run starts.
func TestASlowTakeKeepsItsLock(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		slow    string // the write that is answered late
		refused bool   // the renewal that follows it
	}{
		{"/lock", false},
		{"/state.json", false},
		{"/lock", true},
	} {
		t.Run(fmt.Sprintf("%s, renewal refused %t", strings.TrimPrefix(c.slow, "/"), c.refused), func(t *testing.T) {
			t.Parallel()
			srv, bucket := setup(t)
			cfg := roomy(srv.Endpoint, bucket)
			done := false
			cfg.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				if c.refused && r.Method == http.MethodPut && r.Header.Get("If-Match") != "" && strings.HasSuffix(r.URL.Path, "/lock") {
					return storeAnswer(r, 403, "AccessDenied"), nil
				}
				resp, err := http.DefaultTransport.RoundTrip(r)
				if !done && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, c.slow) {
					done = true
					time.Sleep(cfg.TTL/2 - cfg.Renew/2) // the take ends shortly before the deadline
				}
				return resp, err
			})}
			st, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			l, err := st.Dir("s/r/a").Lock(t.Context())
			if c.refused {
				if err == nil {
					l.Close()
					t.Fatal("the lock was taken")
				}
				if !strings.Contains(err.Error(), "AccessDenied") || strings.Contains(err.Error(), "may be left") {
					t.Error(err)
				}
				if err := opened(t, roomy(srv.Endpoint, bucket)).Dir("s/r/a").Held(t.Context()); err != nil {
					t.Errorf("a lock is left: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			select {
			case <-l.Lost():
				t.Fatal("the lock was lost")
			case <-time.After(cfg.TTL/2 + cfg.Renew/2): // well past the take's deadline
			}
			if err := l.SaveState(t.Context(), []byte("{}")); err != nil {
				t.Error(err)
			}
		})
	}
}
