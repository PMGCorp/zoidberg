//go:build integration

package s3store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/store"
)

// requests is a client that hands every request to act. send carries it out at
// the server, whatever has become of the request by then.
func requests(act func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error)) *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			var err error
			if body, err = io.ReadAll(r.Body); err != nil {
				return nil, err
			}
		}
		return act(r, func() (*http.Response, error) {
			sent := r.Clone(context.WithoutCancel(r.Context()))
			if body != nil {
				sent.Body = io.NopCloser(bytes.NewReader(body))
			}
			return http.DefaultTransport.RoundTrip(sent)
		})
	})}
}

func isLockRequest(r *http.Request, method string) bool {
	return r.Method == method && strings.HasSuffix(r.URL.Path, "/lock")
}

// A take slow enough to have its first renewal due makes it before Lock
// returns. Whatever becomes of that renewal, Lock gives no lost lease, another
// run's lock stays, and ours is gone or the error says it may be left.
func TestTheRenewalOfASlowTake(t *testing.T) {
	type send = func() (*http.Response, error)
	// unanswered keeps the renewal in pending, to be carried out when the case says.
	unanswered := func(r *http.Request, s send, pending *send) (*http.Response, error) {
		*pending = s
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	for _, c := range []struct {
		name string
		// act has every request after the take's first write.
		act          func(t *testing.T, r *http.Request, s send, other store.Dir, pending *send) (*http.Response, error)
		mayBeLeft    bool
		othersIsHeld bool
	}{
		{name: "answered after the deadline", act: func(_ *testing.T, r *http.Request, s send, _ store.Dir, _ *send) (*http.Response, error) {
			resp, err := s()
			if isLockRequest(r, http.MethodPut) && r.Header.Get("If-Match") != "" {
				time.Sleep(400 * time.Millisecond)
			}
			return resp, err
		}},
		{name: "refused, and everything after it", mayBeLeft: true, act: func(_ *testing.T, r *http.Request, s send, _ store.Dir, pending *send) (*http.Response, error) {
			if *pending != nil || isLockRequest(r, http.MethodPut) && r.Header.Get("If-Match") != "" {
				*pending = s // the credentials have ended
				return storeAnswer(r, 403, "ExpiredToken"), nil
			}
			return s()
		}},
		{name: "landed, never answered", act: func(_ *testing.T, r *http.Request, s send, _ store.Dir, pending *send) (*http.Response, error) {
			if isLockRequest(r, http.MethodPut) && r.Header.Get("If-Match") != "" {
				landed(s)
				return unanswered(r, s, pending)
			}
			return s()
		}},
		{name: "lands between the read and the delete", mayBeLeft: true, act: func(_ *testing.T, r *http.Request, s send, _ store.Dir, pending *send) (*http.Response, error) {
			if isLockRequest(r, http.MethodPut) && r.Header.Get("If-Match") != "" {
				return unanswered(r, s, pending)
			}
			if isLockRequest(r, http.MethodDelete) && *pending != nil {
				landed(*pending)
			}
			return s()
		}},
		{name: "another run has the lock by then", othersIsHeld: true, act: func(t *testing.T, r *http.Request, s send, other store.Dir, _ *send) (*http.Response, error) {
			if isLockRequest(r, http.MethodPut) && r.Header.Get("If-Match") != "" {
				if _, err := other.(store.Unlocker).Unlock(context.WithoutCancel(r.Context())); err != nil {
					t.Error(err)
				}
				if _, err := other.Lock(context.WithoutCancel(r.Context())); err != nil {
					t.Error(err)
				}
			}
			return s()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := failedTimeout
			failedTimeout = 500 * time.Millisecond
			t.Cleanup(func() { failedTimeout = old })
			srv, bucket := setup(t)
			other := machine(t, srv, bucket, "other").Dir("s/r/a")
			cfg := testConfig(srv.Endpoint, bucket)
			slept := false
			var pending send
			cfg.HTTPClient = requests(func(r *http.Request, s send) (*http.Response, error) {
				if !slept && isLockRequest(r, http.MethodPut) {
					slept = true
					resp, err := s()
					time.Sleep(testTTL/2 - testRenew*3/4) // past a Renew, short of the deadline
					return resp, err
				}
				return c.act(t, r, s, other, &pending)
			})
			st, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			l, err := st.Dir("s/r/a").Lock(t.Context())
			if err == nil {
				l.Close()
				t.Fatal("Lock gave a lease")
			}
			said := strings.Contains(err.Error(), "may be left")
			held := other.Held(t.Context())
			switch {
			case c.othersIsHeld:
				if !errors.Is(held, store.ErrLocked) || said {
					t.Errorf("the other run's lock: %v; our error: %v", held, err)
				}
			case c.mayBeLeft:
				if !said {
					t.Errorf("our lock may be left (%v), and the error doesn't say so: %v", held, err)
				}
			default:
				if held != nil || said {
					t.Errorf("a lock is left: %v; our error: %v", held, err)
				}
			}
		})
	}
}

// The first renewal comes a Renew after the take's lock write began, however
// long the rest of the take was: not a Renew after the lock was had.
func TestTheFirstRenewalIsTimedFromTheTake(t *testing.T) {
	srv, bucket := setup(t)
	cfg := testConfig(srv.Endpoint, bucket)
	cfg.TTL, cfg.Renew = 8*time.Second, 2*time.Second
	var began time.Time
	renewed := make(chan time.Duration, 1)
	slept := false
	cfg.HTTPClient = requests(func(r *http.Request, s func() (*http.Response, error)) (*http.Response, error) {
		switch {
		case isLockRequest(r, http.MethodPut) && r.Header.Get("If-Match") == "":
			began = time.Now()
		case isLockRequest(r, http.MethodPut):
			select {
			case renewed <- time.Since(began):
			default:
			}
		case !slept && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/state.json"):
			slept = true
			resp, err := s()
			time.Sleep(cfg.Renew * 3 / 4) // the take ends shortly before a Renew
			return resp, err
		}
		return s()
	})
	st, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	select {
	case after := <-renewed:
		if after > cfg.Renew+cfg.Renew*3/8 {
			t.Errorf("the first renewal came %s after the take began, with a Renew of %s", after, cfg.Renew)
		}
	case <-time.After(2 * cfg.Renew):
		t.Error("no renewal")
	}
}
