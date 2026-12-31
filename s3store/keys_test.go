//go:build integration

package s3store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/PMGCorp/zoidberg/store"
)

// listing is a store's client that counts the lists in flight and holds each
// back, the earlier ones in name order longer, so they end out of order. The
// folders in refused are answered with AccessDenied.
type listing struct {
	armed      atomic.Bool
	refused    []string
	now, most  atomic.Int32
	underneath http.RoundTripper
}

func (l *listing) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.URL.Query()
	if !l.armed.Load() || !q.Has("list-type") {
		return l.underneath.RoundTrip(r)
	}
	n := l.now.Add(1)
	defer l.now.Add(-1)
	for m := l.most.Load(); n > m && !l.most.CompareAndSwap(m, n); m = l.most.Load() {
	}
	prefix := q.Get("prefix")
	last := strings.TrimSuffix(prefix, "/")
	time.Sleep(time.Duration(40-int(last[len(last)-1]-'0')*4) * time.Millisecond)
	if slices.Contains(l.refused, prefix) {
		body := `<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>test</Message></Error>`
		return &http.Response{StatusCode: http.StatusForbidden, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	return l.underneath.RoundTrip(r)
}

// tree is a store whose folders are those of the objects, made with client.
func tree(t *testing.T, client *http.Client, objects ...string) store.Store {
	t.Helper()
	srv, bucket := setup(t)
	cfg := testConfig(srv.Endpoint, bucket)
	cfg.HTTPClient = client
	st, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := st.(*s3Store)
	for _, o := range objects {
		key := "team/state/" + o
		if _, err := s.c.PutObject(t.Context(), &s3.PutObjectInput{Bucket: &bucket, Key: &key, Body: strings.NewReader("x")}); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// manyLogs are the objects of n logs, s/r/a00 and on.
func manyLogs(n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("s/r/a%02d/audit/2026/01/01/x.jsonl", i))
	}
	return out
}

func TestKeysAreInOrderWithAFewListsAtATime(t *testing.T) {
	l := &listing{underneath: http.DefaultTransport}
	objects := append(manyLogs(20),
		"audit/2026/x",                                                           // under the prefix itself: no Dir
		"answers/a/audit/x",                                                      // what people who use the store wrote is no Dir
		"s/r/b/audit/2026/x", "s/r/b/aaa/audit/2026/x", "s/r/b/zzz/audit/2026/x", // a Dir with Dirs under it
		"s/r/c/lock", "s/r/d/deep/er/audit/x",
		"t/r/a1/audit/x",
	)
	st := tree(t, &http.Client{Transport: l}, objects...)
	l.armed.Store(true)
	keys, err := st.Keys(t.Context(), func(err error) { t.Error(err) })
	var want []string
	for i := range 20 {
		want = append(want, fmt.Sprintf("s/r/a%02d", i))
	}
	// "aaa" is before "audit" in the store's order, "zzz" after it.
	want = append(want, "s/r/b/aaa", "s/r/b", "s/r/b/zzz", "s/r/d/deep/er", "t/r/a1")
	if err != nil || !slices.Equal(keys, want) {
		t.Errorf("keys %q %v", keys, err)
	}
	if most := l.most.Load(); most < 2 || most > 8 {
		t.Errorf("%d lists in flight at the most", most)
	}
}

func TestKeysWarnsOneAtATimeInOrder(t *testing.T) {
	l := &listing{underneath: http.DefaultTransport, refused: []string{
		"team/state/s/r/a01/", "team/state/s/r/a09/", "team/state/s/r/a11/", "team/state/t/",
	}}
	st := tree(t, &http.Client{Transport: l}, append(manyLogs(12), "t/r/a/audit/x", "u/r/a/audit/x")...)
	l.armed.Store(true)
	var warned []string
	var inside atomic.Bool
	keys, err := st.Keys(t.Context(), func(err error) {
		if !inside.CompareAndSwap(false, true) {
			t.Error("two warnings at once")
		}
		defer inside.Store(false)
		where, _, _ := strings.Cut(err.Error(), ": ")
		warned = append(warned, where)
	})
	var want []string
	for _, p := range l.refused {
		want = append(want, "list s3://"+st.(*s3Store).bucket+"/"+p)
	}
	if err != nil || !slices.Equal(warned, want) {
		t.Errorf("warned %q, err %v", warned, err)
	}
	if len(keys) != 10 || keys[0] != "s/r/a00" || keys[9] != "u/r/a" {
		t.Errorf("keys %q", keys)
	}
}

// A store that stops answering ends Keys after one wait, not one after another,
// whether every list is left unanswered or only one.
func TestKeysEndsAfterOneWaitOnASilentStore(t *testing.T) {
	for _, c := range []struct {
		name   string
		silent func(prefix string) bool
	}{
		{"every folder below", func(p string) bool { return strings.HasPrefix(p, "team/state/s/r/a") }},
		{"one folder", func(p string) bool { return p == "team/state/s/r/a17/" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			SetRequestTimeout(t.Cleanup, time.Second)
			quiet := &silentOn{match: func(r *http.Request) bool { return c.silent(r.URL.Query().Get("prefix")) }}
			st := tree(t, quiet.client(), manyLogs(30)...)
			quiet.armed.Store(true)
			start := time.Now()
			keys, err := st.Keys(t.Context(), func(err error) { t.Error("warned and walked on:", err) })
			if took := time.Since(start); took > 1800*time.Millisecond {
				t.Errorf("took %v", took)
			}
			if !errors.Is(err, store.ErrNotAnswering) || keys != nil || !strings.Contains(err.Error(), "/team/state/s/r/a") {
				t.Errorf("keys %q, err %v", keys, err)
			}
			if n := quiet.tries.Load(); n > 8 {
				t.Errorf("%d requests left unanswered", n)
			}
		})
	}
}

func TestACancelEndsKeys(t *testing.T) {
	quiet := &silentOn{match: func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Query().Get("prefix"), "team/state/s/r/a")
	}}
	st := tree(t, quiet.client(), manyLogs(30)...)
	quiet.armed.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := st.Keys(ctx, func(err error) { t.Error("warned and walked on:", err) })
		ended <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); quiet.tries.Load() < 8; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("only %d lists in flight", quiet.tries.Load())
		}
	}
	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Keys went on after the cancel")
	}
	if n := quiet.tries.Load(); n != 8 {
		t.Errorf("%d requests made", n)
	}
}
