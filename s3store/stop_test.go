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

	"github.com/PMGCorp/zoidberg/internal/lockleft"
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
					age(t, srv, bucket, other)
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

// storeAnswer is an S3 error answer made up in front of the server.
func storeAnswer(r *http.Request, code int, name string) *http.Response {
	body := `<?xml version="1.0"?><Error><Code>` + name + `</Code><Message>test</Message></Error>`
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}
}

// onLock is a client that hands the n'th write and the n'th read of the lock
// object to put and get, when they are set. send does the request at the server.
func onLock(put, get func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error)) *http.Client {
	var puts, gets int
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		act, n := put, &puts
		if r.Method == http.MethodGet {
			act, n = get, &gets
		}
		if act == nil || (r.Method != http.MethodPut && r.Method != http.MethodGet) || !strings.HasSuffix(r.URL.Path, "/lock") {
			return http.DefaultTransport.RoundTrip(r)
		}
		var body []byte
		if r.Body != nil {
			var err error
			if body, err = io.ReadAll(r.Body); err != nil {
				return nil, err
			}
		}
		*n++
		return act(r, *n, func() (*http.Response, error) {
			sent := r.Clone(context.WithoutCancel(r.Context()))
			if body != nil {
				sent.Body = io.NopCloser(bytes.NewReader(body))
			}
			return http.DefaultTransport.RoundTrip(sent)
		})
	})}
}

func landed(send func() (*http.Response, error)) {
	if resp, err := send(); err == nil {
		resp.Body.Close()
	}
}

// Every way out of Lock after a write lets the lock go, or says it may be left.
func TestEveryWayOutOfLockLetsItGo(t *testing.T) {
	old := failedTimeout
	failedTimeout = time.Second
	t.Cleanup(func() { failedTimeout = old })

	type act = func(*http.Request, int, func() (*http.Response, error)) (*http.Response, error)
	// The first write lands and its answer is 500; the retries are answered so.
	then := func(code int, name string) act {
		return func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
			if n == 1 {
				landed(send)
				return storeAnswer(r, 500, "InternalError"), nil
			}
			return storeAnswer(r, code, name), nil
		}
	}
	// The first write lands and its answer is lost, so the retry gets a 412.
	lost := func(_ *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
		if n == 1 {
			landed(send)
			return nil, errors.New("connection reset")
		}
		return send()
	}
	always := func(code int, name string) act {
		return func(r *http.Request, _ int, _ func() (*http.Response, error)) (*http.Response, error) {
			return storeAnswer(r, code, name), nil
		}
	}
	for _, tc := range []struct {
		name string
		acts func(stop context.CancelFunc) (put, get act)
		left bool // the error says the lock may be left, and it is
	}{
		{"a 403 to the retry of a write that landed", func(context.CancelFunc) (act, act) { return then(403, "AccessDenied"), nil }, false},
		{"a 429 to the retry of a write that landed", func(context.CancelFunc) (act, act) { return then(429, "TooManyRequests"), nil }, false},
		{"the read after a conflict is refused twice", func(context.CancelFunc) (act, act) {
			return lost, func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
				if n <= 2 {
					return storeAnswer(r, 403, "AccessDenied"), nil
				}
				return send()
			}
		}, false},
		{"the read after a conflict is stopped", func(stop context.CancelFunc) (act, act) {
			return lost, func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
				if n == 1 {
					stop()
					return storeAnswer(r, 403, "AccessDenied"), nil
				}
				return send()
			}
		}, false},
		{"the read after a conflict hangs until the stop cuts it", func(stop context.CancelFunc) (act, act) {
			return lost, func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
				if n == 1 {
					stop()
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				return send()
			}
		}, false},
		{"stopped before the next round", func(stop context.CancelFunc) (act, act) {
			return lost, func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
				switch n {
				case 1:
					return storeAnswer(r, 403, "AccessDenied"), nil
				case 2:
					stop()
					return storeAnswer(r, 404, "NoSuchKey"), nil
				}
				return send()
			}
		}, false},
		{"the last round ends", func(context.CancelFunc) (act, act) {
			return lost, func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
				if n <= 10 {
					return storeAnswer(r, 404, "NoSuchKey"), nil
				}
				return send()
			}
		}, false},
		{"the read after a failed write fails", func(context.CancelFunc) (act, act) {
			return then(500, "InternalError"), always(500, "InternalError")
		}, true},
		{"the read after a failed write is refused", func(context.CancelFunc) (act, act) {
			return then(500, "InternalError"), always(403, "AccessDenied")
		}, true},
		{"throttled after a write that landed", func(context.CancelFunc) (act, act) {
			return then(429, "TooManyRequests"), always(429, "TooManyRequests")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, bucket := setup(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			c := testConfig(srv.Endpoint, bucket)
			c.HTTPClient = onLock(tc.acts(stop))
			st, err := New(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			l, err := st.Dir("s/r/a").Lock(ctx)
			if err == nil {
				l.Close()
				t.Fatal("the lock was taken")
			}
			if says := strings.Contains(err.Error(), "its lock may be left"); says != tc.left || !strings.Contains(err.Error(), "s/r/a") {
				t.Errorf("says it may be left: %t, want %t, and which lock: %v", says, tc.left, err)
			}
			if _, ok := errors.AsType[*lockleft.Error](err); ok != tc.left {
				t.Errorf("the words are kept apart: %t, want %t: %v", ok, tc.left, err)
			}
			held := machine(t, srv, bucket, "other").Dir("s/r/a").Held(t.Context())
			if tc.left != errors.Is(held, store.ErrLocked) {
				t.Errorf("a lock is left: %v, want %t", held, tc.left)
			}
		})
	}
	t.Run("wrong credentials", func(t *testing.T) {
		srv, bucket := setup(t)
		c := testConfig(srv.Endpoint, bucket)
		c.HTTPClient = onLock(always(403, "AccessDenied"), always(403, "AccessDenied"))
		st, err := New(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.Dir("s/r/a").Lock(t.Context())
		if err == nil || !strings.Contains(err.Error(), "AccessDenied") || strings.Contains(err.Error(), "may be left") {
			t.Errorf("want the plain refusal: %v", err)
		}
	})
}

// A lock found to be ours a round after it was written is trusted from no later
// than that write. A write not answered for longer than that is given up, and
// the lock let go.
func TestALockFoundLaterIsTimedFromItsWrite(t *testing.T) {
	const ttl = 6 * time.Second
	for _, tc := range []struct {
		name  string
		slow  time.Duration // how long the answer to the write that landed takes
		taken bool
	}{
		{"in time", time.Second, true},
		{"too late", ttl/2 + 200*time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, bucket := setup(t)
			other := machine(t, srv, bucket, "other").Dir("s/r/a").(*dir)
			l, err := other.Lock(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			l.(*lease).stopRenewing()
			l.(*lease).timer.Stop()
			time.Sleep(ttl + testGrace + 1100*time.Millisecond)

			var wrote time.Time
			c := testConfig(srv.Endpoint, bucket)
			// A Renew longer than the slow answer, so that the deadline seen is the
			// take's and not that of a renewal made at once after it.
			c.TTL, c.Renew = ttl, ttl/4
			c.HTTPClient = onLock(func(r *http.Request, _ int, send func() (*http.Response, error)) (*http.Response, error) {
				if r.Header.Get("If-Match") == "" || !wrote.IsZero() {
					return send()
				}
				wrote = time.Now()
				landed(send)
				time.Sleep(tc.slow)
				return nil, errors.New("connection reset")
			}, func() func(*http.Request, int, func() (*http.Response, error)) (*http.Response, error) {
				// The read of the write's own retry, which a write that is given
				// up doesn't have.
				refused := !tc.taken
				return func(r *http.Request, _ int, send func() (*http.Response, error)) (*http.Response, error) {
					if !wrote.IsZero() && !refused {
						refused = true
						return storeAnswer(r, 403, "AccessDenied"), nil
					}
					return send()
				}
			}())
			st, err := New(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			got, err := st.Dir("s/r/a").Lock(t.Context())
			if !tc.taken {
				if !errors.Is(err, store.ErrNotAnswering) || strings.Contains(err.Error(), "may be left") {
					t.Errorf("want a store that didn't answer, and no lock left: %v", err)
				}
				if err := other.Held(t.Context()); err != nil {
					t.Errorf("a lock is left: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer got.Close()
			if mono, _ := got.(*lease).deadline(); mono.Sub(wrote) > ttl/2 {
				t.Errorf("trusted %v after the write, at most %v", mono.Sub(wrote), ttl/2)
			}
		})
	}
}

// Another's lock that takes our lock's place before it is dropped stays.
func TestLettingGoKeepsALockThatCameSince(t *testing.T) {
	srv, bucket := setup(t)
	other := machine(t, srv, bucket, "other").Dir("s/r/a").(*dir)
	theirs := []byte(`{"token":"theirs"}`)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/lock") {
			if _, err := other.s.put(context.WithoutCancel(r.Context()), other.lockKey(), theirs, "", false); err != nil {
				return nil, err
			}
		}
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/lock") {
			defer stop()
			r = r.WithContext(context.WithoutCancel(r.Context()))
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Dir("s/r/a").Lock(ctx); err == nil {
		t.Fatal("the lock was taken")
	}
	if data, _, err := other.s.get(t.Context(), other.lockKey()); err != nil || !bytes.Equal(data, theirs) {
		t.Errorf("the other's lock: %q, %v", data, err)
	}
}

// A lapsed lock that goes while it is being taken over is no lock: the next
// round creates one. A bucket that isn't there still says so.
func TestALapsedLockThatVanishes(t *testing.T) {
	for _, gone := range []string{"the lock", "the bucket"} {
		t.Run(gone, func(t *testing.T) {
			srv, bucket := setup(t)
			other := opened(t, roomy(srv.Endpoint, bucket)).Dir("s/r/a").(*dir)
			l, err := other.Lock(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			l.(*lease).stopRenewing()
			l.(*lease).timer.Stop()
			age(t, srv, bucket, other)

			vanished := false
			c := roomy(srv.Endpoint, bucket)
			c.HTTPClient = onLock(func(r *http.Request, _ int, send func() (*http.Response, error)) (*http.Response, error) {
				if gone == "the bucket" && (vanished || r.Header.Get("If-Match") != "") {
					vanished = true
					return storeAnswer(r, 404, "NoSuchBucket"), nil
				}
				if r.Header.Get("If-Match") != "" {
					if err := other.s.del(r.Context(), other.lockKey(), ""); err != nil {
						return nil, err
					}
				}
				return send()
			}, nil)
			st, err := New(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			got, err := st.Dir("s/r/a").Lock(t.Context())
			if gone == "the bucket" {
				if err == nil || !strings.Contains(err.Error(), "NoSuchBucket") || strings.Contains(err.Error(), "may be left") {
					t.Errorf("want the bucket's error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got.Close()
		})
	}
}

// A write that landed, whose answer is lost and whose own read back fails, is
// still ours: Lock reads the lock, finds its token and holds it.
func TestALockWithOurTokenIsOurs(t *testing.T) {
	srv, bucket := setup(t)
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = onLock(func(_ *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
		if n == 1 {
			landed(send)
			return nil, errors.New("connection reset")
		}
		return send()
	}, func(r *http.Request, n int, send func() (*http.Response, error)) (*http.Response, error) {
		if n == 1 {
			return storeAnswer(r, 403, "AccessDenied"), nil
		}
		return send()
	})
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}

// What outlive starts for a stopped run is over once its release returns.
func TestOutliveLeavesNothingRunning(t *testing.T) {
	s := &s3Store{}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	_, release := s.outlive(ctx, time.Now().Add(time.Minute))
	release()
	if s.cutoff.Load() == 0 {
		t.Error("release returned before the wait it started had begun")
	}
}

// The function that releases outlive's context can be called twice.
func TestOutliveIsReleasedTwice(t *testing.T) {
	_, release := (&s3Store{}).outlive(t.Context(), time.Now().Add(time.Minute))
	release()
	release()
}

// A renewal that finds the lock gone stops the run while its state is being
// written. The write that is cut off says the lock was lost, which is what
// happened, not that it was cancelled.
func TestAStateWriteCutOffByALostLock(t *testing.T) {
	srv, bucket := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var held *lease
	cfg := testConfig(srv.Endpoint, bucket)
	cfg.HTTPClient = requests(func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
		if held != nil && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/state.json") {
			held.lose()
			cancel() // as the run does once it hears of it
			return nil, r.Context().Err()
		}
		return send()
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
	held = l.(*lease)
	if err := l.SaveState(ctx, []byte("{}")); !errors.Is(err, store.ErrLost) {
		t.Error(err)
	}
}

// A write the store did and then answered with an error of its own, or didn't
// answer, may have cut the holder off: Unlock says what it doesn't know, and
// gives the holder, for the history to name.
func TestUnlockSaysWhatAStoresErrorLeavesUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, method, object string
		answered             bool // with a 500, every time
		says                 []string
	}{
		{"the fence, answered 500", http.MethodPut, "/state.json", true, []string{"whether the run of alice, since ", "can still save isn't known"}},
		{"the fence, not answered", http.MethodPut, "/state.json", false, []string{"whether the run of alice, since ", "can still save isn't known"}},
		{"the delete, answered 500", http.MethodDelete, "/lock", true, []string{"was removed isn't known", "can't save any more"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			SetRequestTimeout(t.Cleanup, 2*time.Second)
			srv, bucket := setup(t)
			al, err := machine(t, srv, bucket, "alice").Dir("s/r/a").Lock(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer al.Close()
			did := false
			c := testConfig(srv.Endpoint, bucket)
			c.HTTPClient = requests(func(r *http.Request, send func() (*http.Response, error)) (*http.Response, error) {
				if r.Method != tc.method || !strings.HasSuffix(r.URL.Path, tc.object) {
					return send()
				}
				if !did {
					did = true
					landed(send)
				}
				if tc.answered {
					return storeAnswer(r, 500, "InternalError"), nil
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			})
			bob, err := New(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			held, err := bob.Dir("s/r/a").(store.Unlocker).Unlock(ctx)
			if !strings.HasPrefix(held, "alice") || err == nil {
				t.Fatalf("held = %q, err %v", held, err)
			}
			for _, w := range tc.says {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("no %q in: %v", w, err)
				}
			}
			// It did land: the holder is cut off.
			if err := al.SaveState(t.Context(), []byte(`{"run_id":"a"}`)); !errors.Is(err, store.ErrLost) {
				t.Errorf("the holder's save: %v", err)
			}
		})
	}
}
