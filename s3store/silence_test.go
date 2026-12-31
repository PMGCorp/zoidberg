package s3store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/store"
)

type doer func(*http.Request) (*http.Response, error)

func (f doer) Do(r *http.Request) (*http.Response, error) { return f(r) }

// trickle gives one byte of left at a time, a pause before each, and nothing
// more once ctx is over. With stall set it then waits for ctx instead of ending.
type trickle struct {
	ctx   context.Context
	left  int
	pause time.Duration
	stall bool
}

func (t *trickle) Read(p []byte) (int, error) {
	if t.left == 0 {
		if !t.stall {
			return 0, io.EOF
		}
		<-t.ctx.Done()
		return 0, t.ctx.Err()
	}
	select {
	case <-t.ctx.Done():
		return 0, t.ctx.Err()
	case <-time.After(t.pause):
	}
	t.left--
	p[0] = 'x'
	return 1, nil
}

func (t *trickle) Close() error { return nil }

// A request is given up only when the store is silent: one that keeps moving,
// as far as the client sees it move, may take longer than the limit.
func TestOnlySilenceEndsARequest(t *testing.T) {
	const limit, pause, bytesOf = 500 * time.Millisecond, 100 * time.Millisecond, 8
	SetRequestTimeout(t.Cleanup, limit)
	answer := func(body io.ReadCloser) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	}
	unanswered := func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	// upload takes the request's body a piece at a time.
	upload := func(r *http.Request) error {
		p := make([]byte, 1)
		for {
			select {
			case <-r.Context().Done():
				return r.Context().Err()
			case <-time.After(pause):
			}
			if _, err := r.Body.Read(p); err == io.EOF {
				return nil
			} else if err != nil {
				return err
			}
		}
	}
	for _, c := range []struct {
		name string
		send string
		do   doer
		busy time.Duration // between two reads of the answer
		gave bool
	}{
		{name: "no answer", do: unanswered, gave: true},
		{name: "an answer that stops", do: func(r *http.Request) (*http.Response, error) {
			return answer(&trickle{ctx: r.Context(), left: 2, pause: pause, stall: true})
		}, gave: true},
		{name: "an answer that keeps arriving", do: func(r *http.Request) (*http.Response, error) {
			return answer(&trickle{ctx: r.Context(), left: bytesOf, pause: pause})
		}},
		{name: "a reader that is busy", do: func(r *http.Request) (*http.Response, error) {
			return answer(&trickle{ctx: r.Context(), left: 2, pause: pause})
		}, busy: limit + pause},
		{name: "a body that keeps being sent", send: "12345678", do: func(r *http.Request) (*http.Response, error) {
			if err := upload(r); err != nil {
				return nil, err
			}
			return answer(http.NoBody)
		}},
		{name: "a body the store stops taking", send: "12345678", do: func(r *http.Request) (*http.Response, error) {
			r.Body.Read(make([]byte, 1))
			return unanswered(r)
		}, gave: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			told := 0
			client := silenceClient{c.do, func() { told++ }}
			var body io.Reader
			if c.send != "" {
				body = bytes.NewReader([]byte(c.send))
			}
			r, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://example.invalid/", body)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(r)
			if err == nil {
				p := make([]byte, 1)
				for err == nil {
					_, err = resp.Body.Read(p)
					time.Sleep(c.busy)
				}
				if err == io.EOF {
					err = nil
				}
				resp.Body.Close()
			}
			switch {
			case !c.gave && err != nil:
				t.Fatal(err)
			case c.gave && !errors.Is(err, store.ErrNotAnswering):
				t.Fatalf("%v, want store.ErrNotAnswering", err)
			case c.gave && (err.Error() != "the store didn't answer within 500ms" || told != 1):
				t.Errorf("said %q, told %d times", err, told)
			}
		})
	}
}

// The end of an upload drains from buffers where nothing is seen to move, so
// the answer is waited for longer by the size of what was sent, up to what the
// buffers can hold.
func TestTheAnswerToAnUploadIsWaitedForByItsSize(t *testing.T) {
	const limit = 300 * time.Millisecond
	SetRequestTimeout(t.Cleanup, limit)
	oldRate, oldHeld := slowUpload, uploadBuffered
	slowUpload, uploadBuffered = 10_000, 10_000 // a second more at most
	t.Cleanup(func() { slowUpload, uploadBuffered = oldRate, oldHeld })
	for _, c := range []struct {
		name  string
		size  int
		drain time.Duration // from the last byte handed over to the answer
		gave  string        // what a request that is given up says
	}{
		{name: "still draining", size: 10_000, drain: limit + 500*time.Millisecond},
		{name: "silent", size: 10_000, drain: time.Hour, gave: "the store didn't answer within 1.3s"},
		{name: "more than the buffers hold", size: 1 << 20, drain: time.Hour, gave: "the store didn't answer within 1.3s"},
		{name: "a small body", size: 8, drain: time.Hour, gave: "the store didn't answer within 300ms"},
	} {
		t.Run(c.name, func(t *testing.T) {
			client := silenceClient{doer(func(r *http.Request) (*http.Response, error) {
				// The buffers take the whole body at once.
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return nil, err
				}
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(c.drain):
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				}
			}), func() {}}
			r, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://example.invalid/", bytes.NewReader(make([]byte, c.size)))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(r)
			if err == nil {
				resp.Body.Close()
			}
			switch {
			case c.gave == "" && err != nil:
				t.Fatal(err)
			case c.gave != "" && (!errors.Is(err, store.ErrNotAnswering) || err.Error() != c.gave):
				t.Errorf("%v, want %q", err, c.gave)
			}
		})
	}
}

// Once an upload is answered, a read of the answer has the plain limit again,
// and says so.
func TestAnAnswerThatStopsAfterAnUpload(t *testing.T) {
	SetRequestTimeout(t.Cleanup, 300*time.Millisecond)
	oldRate := slowUpload
	slowUpload = 10_000
	t.Cleanup(func() { slowUpload = oldRate })
	client := silenceClient{doer(func(r *http.Request) (*http.Response, error) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return nil, err
		}
		body, w := io.Pipe()
		context.AfterFunc(r.Context(), func() { w.CloseWithError(r.Context().Err()) })
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	}), func() {}}
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://example.invalid/", bytes.NewReader(make([]byte, 10_000)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	const want = "the store didn't answer within 300ms"
	if _, err := resp.Body.Read(make([]byte, 1)); !errors.Is(err, store.ErrNotAnswering) || err.Error() != want {
		t.Errorf("%v, want %q", err, want)
	}
}

// A shorter limit of the caller's and a signal stay what they were: the request
// ends then, and isn't called unanswered.
func TestTheCallersEndStaysItsOwn(t *testing.T) {
	SetRequestTimeout(t.Cleanup, time.Minute)
	client := silenceClient{doer(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}), func() { t.Error("called silent") }}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(r); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, store.ErrNotAnswering) {
		t.Errorf("%v, want the caller's deadline", err)
	}
}
