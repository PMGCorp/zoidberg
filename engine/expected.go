package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/PMGCorp/zoidberg/internal/expected"
	"github.com/PMGCorp/zoidberg/internal/printable"
)

// Expected says why Check is about to answer not done:
// env.Expected("3 replicas ready", "2") reads "expected 3 replicas ready,
// found 2". Call it before returning, done or not: it counts only when that
// same Check returns false with no error, and the last call in one Check
// wins. An empty found reads "found nothing", an empty expected leaves only
// the found half, and two empty values say nothing. A [Manual] step's or a
// [Gate]'s words are not shown.
//
// The words are yours and the found value is the system's. It is shown in the
// output and stored for good in the run history, where anyone who can read
// the history can read it, so never pass a secret. Only credentials made for
// the run are taken out: a password read from an env: or keychain: reference
// is not. Each value is printed on one line and cut when long.
//
// Call it from Check's goroutine. On a nil Env it does nothing.
func (e *Env) Expected(expected, found string) {
	if e == nil {
		return
	}
	e.said = expectation{expected, found}
}

// expectation is what a Check said it expected and found.
type expectation struct{ expected, found string }

func (w expectation) String() string { return expected.Words(w.expected, w.found) }

// after is err with the words after its message; errors.Is and As still find
// err.
func (w expectation) after(err error) error {
	if s := w.String(); s != "" {
		return fmt.Errorf("%w: %s", err, s)
	}
	return err
}

// check calls s.Check and returns, with its answer, what it said with
// Expected, ready to be shown. There are words only when it answered not done
// with no error, so old words never stand beside a new result.
func (e *Env) check(ctx context.Context, s Step) (bool, expectation, error) {
	e.said = expectation{}
	done, err := s.Check(ctx, e)
	said := e.said
	e.said = expectation{}
	if _, asks := s.(question); asks || done || err != nil {
		return done, expectation{}, err
	}
	return done, expectation{e.shown(said.expected), e.shown(said.found)}, nil
}

// shown is v as every place shows it: without the run's credentials, on one
// line and cut. The credentials go first: they are found only while whole.
func (e *Env) shown(v string) string {
	v = e.redacted(v)
	if strings.TrimSpace(v) == "" {
		return ""
	}
	return cutText(printable.Line(v))
}
