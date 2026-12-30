//go:build integration

package s3store

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/store"
)

// A take whose answer comes after another run has taken the lapsed lock over
// leaves that run's lease and state alone.
func TestALateTakeLeavesTheNextHolderAlone(t *testing.T) {
	for _, late := range []string{"/lock", "/state.json"} {
		t.Run(strings.TrimPrefix(late, "/"), func(t *testing.T) {
			srv, bucket := setup(t)
			bst := machine(t, srv, bucket, "b")
			var b store.Lease
			// Once another run has taken the lock over: the write of the lock is
			// answered, or the read of the state reaches the server, only then.
			done := false
			c := testConfig(srv.Endpoint, bucket)
			c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				method := http.MethodPut
				if late == "/state.json" {
					method = http.MethodGet
				}
				if done || r.Method != method || !strings.HasSuffix(r.URL.Path, late) {
					return http.DefaultTransport.RoundTrip(r)
				}
				done = true
				var resp *http.Response
				var err error
				if late == "/lock" {
					resp, err = http.DefaultTransport.RoundTrip(r)
				}
				time.Sleep(testTTL + testGrace + 1100*time.Millisecond)
				l, lerr := bst.Dir("s/r/a").Lock(t.Context())
				if lerr != nil {
					t.Error(lerr)
				} else {
					if serr := l.SaveState(t.Context(), []byte("one")); serr != nil {
						t.Error(serr)
					}
					b = l
				}
				if late == "/state.json" {
					resp, err = http.DefaultTransport.RoundTrip(r.WithContext(context.WithoutCancel(r.Context())))
				}
				return resp, err
			})}
			st, err := New(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			if a, err := st.Dir("s/r/a").Lock(t.Context()); err == nil {
				a.Close()
				t.Error("the late take was taken")
			} else {
				t.Log(err)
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
