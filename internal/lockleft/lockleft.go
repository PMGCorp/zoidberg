// Package lockleft is the error of a run that may have left a lock behind, so
// that what rewords such an error can keep the words that say so.
package lockleft

import (
	"errors"
	"fmt"
	"io"

	"github.com/PMGCorp/zoidberg/internal/printable"
)

// Error is Err with Note, which says that a lock may be left, after it.
type Error struct {
	Err  error
	Note string
}

func (e *Error) Error() string { return e.Err.Error() + e.Note }

func (e *Error) Unwrap() error { return e.Err }

// Add is err with note after it, and err itself when there is nothing to add.
func Add(err error, note string) error {
	if note == "" {
		return err
	}
	return &Error{err, note}
}

// Note is the words err has for a lock that may be left, "" when it has none.
func Note(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Note
	}
	return ""
}

// Close lets go of lease, a lock that was taken, and warns on w when the lock
// may be left. What a command did stands either way.
func Close(lease io.Closer, w io.Writer) {
	if err := lease.Close(); Note(err) != "" {
		fmt.Fprintf(w, "warning: %s\n", printable.Line(err.Error()))
	}
}
