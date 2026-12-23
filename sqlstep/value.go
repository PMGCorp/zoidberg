package sqlstep

import (
	"context"
	"errors"
	"fmt"
)

// ValueExecutor reads one value. The executors of sqlexec, mysqlexec and
// mssqlexec and the Fake are one, as well as being an Executor.
type ValueExecutor interface {
	// Value returns the value of query, which must return one row of one
	// column, read the way Exists reads: it is for a query that changes
	// nothing. The value is text: numbers are in digits, a time has a zone
	// only when its column has one, and booleans are as the database has
	// them. No row is ErrNoRow and NULL is ErrNull, never "" or 0.
	Value(ctx context.Context, query string, args ...any) (string, error)
}

var (
	// ErrNoRow says the query of a Value returned no row.
	ErrNoRow = errors.New("the query returned no row")
	// ErrNull says the query of a Value returned NULL.
	ErrNull = errors.New("the query returned NULL")
)

// Value reads the value of q with exec, such as a number to show before a
// confirmation. exec must be a ValueExecutor too. What is read this way is
// not a secret the run knows about, so it is not redacted: don't read one.
func Value(ctx context.Context, exec Executor, q Query) (string, error) {
	if exec == nil {
		return "", errors.New("no SQL executor")
	}
	v, ok := exec.(ValueExecutor)
	if !ok {
		return "", fmt.Errorf("%T can't read a value: it has no Value method", exec)
	}
	s, err := v.Value(ctx, q.SQL, q.Args...)
	if err != nil {
		return "", fmt.Errorf("value query: %w", err)
	}
	return s, nil
}
