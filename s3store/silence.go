package s3store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/PMGCorp/zoidberg/store"
)

// requestTimeout is how long a request may wait on the store with no byte sent
// or received before it is given up. It is for each try of each request, and a
// transfer that keeps moving doesn't run into it.
var requestTimeout = time.Minute

// What of a request's body may still be on its way once it is handed over: it
// waits in buffers, out of sight, and nothing moves here while they drain. So
// the wait for the answer is longer by the time that the body, up to
// uploadBuffered of it, takes at slowUpload bytes a second.
var (
	slowUpload     = 4 << 10
	uploadBuffered = 2 << 20
)

// silenceClient gives up on a request the store has gone silent on. The SDK
// sets no limit of its own, so such a request would wait until the run was
// stopped.
type silenceClient struct {
	c      s3.HTTPClient
	silent func() // told of a request given up
}

// silentError is what a request that was given up fails with.
type silentError struct{ after time.Duration }

func (e silentError) Error() string {
	return fmt.Sprintf("%v within %v", store.ErrNotAnswering, e.after)
}

func (e silentError) Unwrap() error { return store.ErrNotAnswering }

// CanceledError tells the SDK not to try again: another try of a store that has
// been silent this long would wait as long.
func (silentError) CanceledError() bool { return true }

func (s silenceClient) Do(r *http.Request) (*http.Response, error) {
	limit := requestTimeout
	ctx, cancel := context.WithCancelCause(r.Context())
	var mu sync.Mutex // guards wait, handed and sending
	wait, handed, sending := limit, 0, true
	timer := time.AfterFunc(limit, func() {
		mu.Lock()
		defer mu.Unlock()
		cancel(silentError{wait})
	})
	// failed is err, unless it is of the request having been given up here: the
	// end of the caller's own context stays what it was.
	failed := func(err error) error {
		gaveUp, ok := errors.AsType[silentError](context.Cause(ctx))
		if err == nil || errors.Is(err, io.EOF) || !ok {
			return err
		}
		s.silent()
		return gaveUp
	}
	// sent is told of each piece of the body the transport takes. A read of it
	// after the answer doesn't start the timer again.
	sent := func(n int) {
		mu.Lock()
		defer mu.Unlock()
		if !sending {
			return
		}
		handed = min(handed+n, uploadBuffered)
		drain := time.Duration(handed) * time.Second / time.Duration(slowUpload)
		// In steps, so a small body leaves the limit what it says it is.
		wait = limit + drain.Truncate(limit/60)
		timer.Reset(wait)
	}
	r = r.WithContext(ctx)
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = sentBody{r.Body, sent}
	}
	resp, err := s.c.Do(r)
	mu.Lock()
	sending = false
	if timer.Stop() {
		wait = limit // of each read of the answer from here on
	}
	mu.Unlock()
	if err != nil {
		err = failed(err)
		cancel(nil)
		return resp, err
	}
	resp.Body = answerBody{resp.Body, timer, limit, failed, cancel}
	return resp, nil
}

// sentBody is a request's body: each piece the transport takes is progress.
type sentBody struct {
	io.ReadCloser
	moved func(n int)
}

func (b sentBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.moved(n)
	return n, err
}

// answerBody is a response's body. The time runs only while a read waits for
// the store, not while the reader is busy with what it got.
type answerBody struct {
	io.ReadCloser
	timer  *time.Timer
	limit  time.Duration
	failed func(error) error
	cancel context.CancelCauseFunc
}

func (b answerBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.limit)
	n, err := b.ReadCloser.Read(p)
	b.timer.Stop()
	return n, b.failed(err)
}

func (b answerBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}
