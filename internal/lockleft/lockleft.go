// Package lockleft is the error of a run that may have left a lock behind, so
// that what rewords such an error can keep the words that say so.
package lockleft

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
