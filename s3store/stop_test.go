//go:build integration

package s3store

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/store"
)

// lockWrites is a client that hands each write of a lock object to act while
// armed. send sends it to the server, whatever has become of the request.
func lockWrites(armed *atomic.Bool, act func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error)) *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if !armed.Load() || r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/lock") {
			return http.DefaultTransport.RoundTrip(r)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return act(r, func() (*http.Response, error) {
			sent := r.Clone(context.WithoutCancel(r.Context()))
			sent.Body = io.NopCloser(bytes.NewReader(body))
			return http.DefaultTransport.RoundTrip(sent)
		})
	})}
}

// A Lock that is stopped, or whose write isn't answered, leaves no lock of its
// own behind, whenever the write lands, and never removes another's.
func TestAFailedLockLeavesNoLock(t *testing.T) {
	old := failedTimeout
	failedTimeout = time.Second
	t.Cleanup(func() { failedTimeout = old })

	var later sync.WaitGroup // writes that land after their request was given up
	type write = func(*http.Request, func() (*http.Response, error)) (*http.Response, error)
	for _, tc := range []struct {
		name    string
		act     func(stop context.CancelFunc) write
		stopped bool
		left    bool // the error says the lock may be left
	}{
		{"lands before the stop", func(stop context.CancelFunc) write {
			return func(_ *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
				resp, err := send()
				stop()
				return resp, err
			}
		}, true, false},
		{"lands after the stop", func(stop context.CancelFunc) write {
			return func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
				stop()
				select {
				case <-r.Context().Done():
					later.Go(func() {
						time.Sleep(200 * time.Millisecond)
						if resp, err := send(); err == nil {
							resp.Body.Close()
						}
					})
					return nil, r.Context().Err()
				case <-time.After(100 * time.Millisecond):
					return send()
				}
			}
		}, true, false},
		{"never lands", func(stop context.CancelFunc) write {
			return func(r *http.Request, _ func() (*http.Response, error)) (*http.Response, error) {
				stop()
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
		}, true, true},
		{"lands, and no answer comes", func(context.CancelFunc) write {
			var landed atomic.Bool
			return func(_ *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
				if !landed.Swap(true) {
					if resp, err := send(); err == nil {
						resp.Body.Close()
					}
				}
				return nil, errors.New("connection reset")
			}
		}, false, false},
	} {
		for _, takeover := range []bool{false, true} {
			name := tc.name
			if takeover {
				name += ", a takeover"
			}
			t.Run(name, func(t *testing.T) {
				srv, bucket := setup(t)
				var before lockRecord
				other := machine(t, srv, bucket, "other").Dir("s/r/a").(*dir)
				if takeover {
					l, err := other.Lock(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					l.(*lease).stopRenewing()
					l.(*lease).timer.Stop()
					time.Sleep(testTTL + testGrace + 1100*time.Millisecond)
					if before, _, err = other.readLock(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				var armed atomic.Bool
				c := testConfig(srv.Endpoint, bucket)
				act := tc.act(stop)
				c.HTTPClient = lockWrites(&armed, func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
					if takeover && r.Header.Get("If-Match") == "" {
						return send() // refused: the lock is there
					}
					return act(r, send)
				})
				st, err := New(t.Context(), c)
				if err != nil {
					t.Fatal(err)
				}
				armed.Store(true)

				var l store.Lease
				within(t, "the lock", 3*time.Second, func() { l, err = st.Dir("s/r/a").Lock(ctx) })
				later.Wait()
				if err == nil {
					l.Close()
					t.Fatal("the lock was taken")
				}
				if errors.Is(err, context.Canceled) != tc.stopped {
					t.Errorf("stopped %t: %v", tc.stopped, err)
				}
				if says := strings.Contains(err.Error(), "its lock may be left: it lapses by itself after "); says != tc.left {
					t.Errorf("says it may be left: %t, want %t: %v", says, tc.left, err)
				}
				rec, _, err := other.readLock(t.Context())
				switch {
				case takeover && tc.left: // the takeover never happened
					if err != nil || rec.Token != before.Token {
						t.Errorf("the other holder's lock: %+v, %v", rec, err)
					}
				case !errors.Is(err, store.ErrNotExist):
					b, _ := json.Marshal(rec)
					t.Errorf("a lock is left: %s %v", b, err)
				}
			})
		}
	}
}

// A run that is stopped while another holds the lock leaves that lock.
func TestAStoppedLockKeepsAnothersLock(t *testing.T) {
	srv, bucket := setup(t)
	held, err := machine(t, srv, bucket, "other").Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var armed atomic.Bool
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = lockWrites(&armed, func(_ *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
		resp, err := send()
		stop()
		return resp, err
	})
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	if _, err := st.Dir("s/r/a").Lock(ctx); err == nil {
		t.Fatal("two hold the lock")
	}
	if err := machine(t, srv, bucket, "third").Dir("s/r/a").Held(t.Context()); !errors.Is(err, store.ErrLocked) {
		t.Errorf("the other's lock: %v", err)
	}
}
