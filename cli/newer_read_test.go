package cli

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/PMGCorp/zoidberg/store"
)

// fakeAudit is a log whose reads do what the test says. Without back, a read
// from the end finds nothing.
type fakeAudit struct {
	store.Audit
	back, read func(ctx context.Context, fn func(store.Line) bool) error
}

func (a fakeAudit) ReadBackward(ctx context.Context, fn func(store.Line) bool) error {
	if a.back == nil {
		return nil
	}
	return a.back(ctx, fn)
}

func (a fakeAudit) Read(ctx context.Context, fn func(store.Line) bool) error { return a.read(ctx, fn) }

// After a log that can't be read, or a cancel, no more reads are started.
func TestReadOthersStopsStarting(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled=%v", cancelled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var started atomic.Int32
				first, rest := make(chan struct{}), make(chan struct{})
				logs := make([]*otherLog, 3*lookReaders)
				for i := range logs {
					wait, gives := rest, error(nil)
					if i == 0 && !cancelled {
						wait, gives = first, errors.New("broken")
					}
					logs[i] = &otherLog{audit: fakeAudit{read: func(context.Context, func(store.Line) bool) error {
						started.Add(1)
						<-wait
						return gives
					}}}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() {
					readOthers(ctx, logs, time.Time{})
					close(done)
				}()
				synctest.Wait()
				if cancelled {
					cancel()
				} else {
					close(first)
				}
				synctest.Wait()
				close(rest)
				<-done
				if n := started.Load(); n != lookReaders {
					t.Errorf("%d reads started, want %d", n, lookReaders)
				}
			})
		})
	}
}

// A store that doesn't answer the read from the end isn't asked again. After
// another error the log is read whole, however old what was read of it is.
func TestReadOthersAfterAFailedReadFromTheEnd(t *testing.T) {
	old := store.Line{Data: []byte(`{"time":"2020-01-01T00:00:00Z","run_id":"r","event":"end"}`)}
	silent := fmt.Errorf("bucket: %w", store.ErrNotAnswering)
	for name, test := range map[string]struct {
		gives, want error
		reads       int
	}{
		"silent": {gives: silent, want: silent, reads: 0},
		"broken": {gives: errors.New("broken"), reads: 1},
		"none":   {reads: 0}, // read to its old line without an error: skipped
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			l := &otherLog{audit: fakeAudit{
				back: func(_ context.Context, fn func(store.Line) bool) error {
					fn(old)
					return test.gives
				},
				read: func(context.Context, func(store.Line) bool) error {
					reads++
					return nil
				},
			}}
			readOthers(t.Context(), []*otherLog{l}, time.Now())
			if reads != test.reads || l.err != test.want {
				t.Errorf("%d reads of the whole log, want %d; error %v, want %v", reads, test.reads, l.err, test.want)
			}
		})
	}
}

// oneLogStore has one other log beside the run's own.
type oneLogStore struct {
	store.Store
	other fakeAudit
}

type oneLogDir struct {
	store.Dir
	audit store.Audit
}

func (d oneLogDir) Audit() store.Audit { return d.audit }

func (s oneLogStore) Keys(context.Context, func(error)) ([]string, error) {
	return []string{"s/r/own", "s/r/other"}, nil
}

func (s oneLogStore) Dir(key string) store.Dir {
	if key == "s/r/own" {
		return oneLogDir{audit: fakeAudit{read: func(context.Context, func(store.Line) bool) error { return nil }}}
	}
	return oneLogDir{audit: s.other}
}

// A look cancelled while it reads is an error, even when the reads end well.
func TestACancelledLookIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	read := false
	st := oneLogStore{other: fakeAudit{read: func(context.Context, func(store.Line) bool) error {
		read = true
		cancel()
		return nil
	}}}
	o := revertOrigin{key: "s/r/own", run: "r", things: []thing{{key: "k"}}}
	if _, err := o.look(ctx, &globals{}, st); !read || !errors.Is(err, context.Canceled) {
		t.Errorf("read %v, error: %v", read, err)
	}
}
