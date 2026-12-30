package engine

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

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
// A Check that calls another step's Check with the same env gets that one's
// words too: call Expected after it, with two empty values to say nothing.
//
// The expected value is yours and the found value is the system's. Both are
// shown in the output and stored for good in the run history, where anyone
// who can read the history can read them, so never pass a secret. Only
// credentials made for the run are taken out: a password read from an env: or
// keychain: reference is not. Each value is printed on one line, without the
// white space around it, and cut when long.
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

// shown is v as every place shows it: without the run's credentials and the
// white space around it, on one line and cut. The credentials go first, while
// the value is as the check gave it: a cut one would not be found.
func (e *Env) shown(v string) string {
	return cutEscaped(strings.TrimSpace(e.redacted(v)))
}

// cutEscaped is v on one line, as printable.Line has it, cut to maxChangeLine
// bytes between two characters, so never inside an escape.
func cutEscaped(v string) string {
	var b strings.Builder
	for len(v) > 0 {
		_, size := utf8.DecodeRuneInString(v)
		next := printable.Line(v[:size])
		if b.Len()+len(next) > maxChangeLine {
			return b.String() + " [...]"
		}
		b.WriteString(next)
		v = v[size:]
	}
	return b.String()
}
