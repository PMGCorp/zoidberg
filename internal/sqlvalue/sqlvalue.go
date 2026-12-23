// Package sqlvalue reads the one value of a query's result, the same way for
// each SQL executor.
package sqlvalue

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/PMGCorp/zoidberg/sqlstep"
)

// Read returns the value of rows, which must be one result of one row of one
// column, and closes rows. It never makes a value up: no row is sqlstep.ErrNoRow and NULL
// is sqlstep.ErrNull.
func Read(rows *sql.Rows) (string, error) {
	v, typ, err := read(rows)
	if err != nil {
		return "", err
	}
	return format(v, typ)
}

// ReadMySQL is Read for go-sql-driver/mysql, whose parseTime gives a zero date
// such as 0000-00-00 as Go's zero time: that is an error, not the year 1. The
// other databases have real dates in the year 1.
func ReadMySQL(rows *sql.Rows) (string, error) {
	v, typ, err := read(rows)
	if err != nil {
		return "", err
	}
	if t, ok := v.(time.Time); ok && t.IsZero() {
		return "", errors.New("the value is a zero date, which parseTime can't give: convert it to text in the query")
	}
	return format(v, typ)
}

// read returns the value, as the driver gives it, and its column's type name.
func read(rows *sql.Rows) (any, string, error) {
	defer rows.Close()
	cols, err := rows.ColumnTypes()
	if err != nil {
		return nil, "", err
	}
	var v any
	var n int
	if len(cols) == 1 && rows.Next() {
		if err := rows.Scan(&v); err != nil {
			return nil, "", err
		}
		n = 1
		if rows.Next() {
			n = 2
		}
	}
	// A second result, from a batch or a procedure, is refused as a second row
	// is. Each is read through, so that an error in one isn't lost.
	var more bool
	for rows.NextResultSet() {
		more = true
		for rows.Next() {
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	// Close reads the rest of the batch, so its errors count too.
	if err := rows.Close(); err != nil {
		return nil, "", err
	}
	switch {
	case more:
		return nil, "", errors.New("the query returned more than one result")
	case len(cols) != 1:
		return nil, "", fmt.Errorf("the query returned %d columns, not one", len(cols))
	case n == 0:
		return nil, "", sqlstep.ErrNoRow
	case n > 1:
		return nil, "", errors.New("the query returned more than one row")
	}
	return v, cols[0].DatabaseTypeName(), nil
}

// format is v, from a column of the database's type typ, as text. Numbers
// are in digits, never with an exponent, and a time has a zone only when its
// column has one.
func format(v any, typ string) (string, error) {
	// A float read from a 4-byte column is printed as one, so 0.1 isn't
	// 0.10000000149011612.
	bits := 64
	if typ == "FLOAT4" || typ == "REAL" || typ == "FLOAT" {
		bits = 32
	}
	switch v := v.(type) {
	case nil:
		return "", sqlstep.ErrNull
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32), nil
	case float64:
		// SQL Server calls its 8-byte type FLOAT, MySQL its 4-byte one, and
		// MySQL's driver returns a float32 for that.
		if typ == "FLOAT" {
			bits = 64
		}
		return strconv.FormatFloat(v, 'f', -1, bits), nil
	case time.Time:
		return v.Format(timeLayout(typ)), nil
	case []byte:
		// MySQL returns a BIT as its bytes, and SQL Server a
		// uniqueidentifier as 16 of them: neither reads as the value.
		if typ == "BIT" || typ == "UNIQUEIDENTIFIER" {
			return "", fmt.Errorf("a %s value: convert it to text or a number in the query", typ)
		}
		return text(string(v))
	case string:
		return text(v)
	}
	return fmt.Sprint(v), nil // integers and booleans
}

func text(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", errors.New("the value isn't UTF-8 text: convert it in the query")
	}
	return s, nil
}

func timeLayout(typ string) string {
	switch typ {
	case "DATE":
		return time.DateOnly
	case "TIME":
		return "15:04:05.999999999"
	case "TIMESTAMP", "DATETIME", "DATETIME2", "SMALLDATETIME":
		return "2006-01-02 15:04:05.999999999"
	}
	return time.RFC3339Nano
}
