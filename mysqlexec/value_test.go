//go:build integration

package mysqlexec

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/mytest"
	"github.com/PMGCorp/zoidberg/sqlstep"
)

// Every form of one value, and every way there is none, against MySQL, with
// times as text and with the DSN's parseTime.
func TestValue(t *testing.T) {
	port, db := startMySQL(t)
	for _, stmt := range []string{
		"CREATE TABLE kept (id int)",
		"CREATE TABLE types (f FLOAT, g FLOAT, d DOUBLE, e DOUBLE, b BIT(8), at DATETIME(1), ts TIMESTAMP, day DATE, tm TIME)",
		"INSERT INTO types VALUES (16777216, 0.1, 1000000, 0.0000001, b'1', '2026-01-02 03:04:05.5', '2026-01-02 03:04:05', '2026-01-02', '03:04:05')",
	} {
		if err := db.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	for name, db := range map[string]*DB{
		"text times": db,
		"parseTime":  openDSN(t, withParam(mytest.DSN(port, mytest.Admin, mytest.Admin), "parseTime", "true")),
	} {
		for _, tt := range []struct{ query, want string }{
			{"SELECT 3", "3"},
			{"SELECT 0", "0"},
			{"SELECT CAST(18446744073709551615 AS UNSIGNED)", "18446744073709551615"},
			{"SELECT CAST(12.5 AS DECIMAL(10,4))", "12.5000"},
			{"SELECT CAST(100000000000000000000 AS DECIMAL(30,0))", "100000000000000000000"},
			// MySQL itself sends a FLOAT with six digits.
			{"SELECT f FROM types", "16777200"},
			{"SELECT g FROM types", "0.1"},
			{"SELECT d FROM types", "1000000"},
			{"SELECT e FROM types", "0.0000001"},
			{"SELECT 'žluť 日本'", "žluť 日本"},
			{"SELECT ''", ""},
			{"SELECT TRUE", "1"},
			{"SELECT at FROM types", "2026-01-02 03:04:05.5"},
			{"SELECT ts FROM types", "2026-01-02 03:04:05"},
			{"SELECT day FROM types", "2026-01-02"},
			{"SELECT tm FROM types", "03:04:05"},
		} {
			if got, err := db.Value(t.Context(), tt.query); err != nil || got != tt.want {
				t.Errorf("%s: %s = %q, %v; want %q", name, tt.query, got, err, tt.want)
			}
		}
	}
	if got, err := db.Value(t.Context(), "SELECT ? + 1", 41); err != nil || got != "42" {
		t.Errorf("with an argument = %q, %v; want 42", got, err)
	}
	for _, tt := range []struct {
		query string
		is    error
		says  string
	}{
		{"SELECT id FROM kept", sqlstep.ErrNoRow, ""},
		{"SELECT NULL", sqlstep.ErrNull, ""},
		{"SELECT MAX(id) FROM kept", sqlstep.ErrNull, ""},
		{"SELECT 1 UNION ALL SELECT 2", nil, "more than one row"},
		{"SELECT 1, 2", nil, "2 columns"},
		{"DO 1", nil, "0 columns"},
		{"SELECT b FROM types", nil, "BIT value"},
		{"SELECT X'FF00'", nil, "isn't UTF-8"},
		{"CREATE TABLE sneaky (id int)", nil, "READ ONLY"},
		{"INSERT INTO kept VALUES (1)", nil, "READ ONLY"},
	} {
		got, err := db.Value(t.Context(), tt.query)
		if err == nil || got != "" || tt.is != nil && !errors.Is(err, tt.is) || !strings.Contains(err.Error(), tt.says) {
			t.Errorf("%s = %q, %v; want %v %s", tt.query, got, err, tt.is, tt.says)
		}
	}
	// A procedure can return several results: one is a value, two aren't.
	for _, stmt := range []string{
		"CREATE PROCEDURE one() BEGIN SELECT 1; END",
		"CREATE PROCEDURE two() BEGIN SELECT 1; SELECT 2; END",
	} {
		if err := db.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := db.Value(t.Context(), "CALL one()"); err != nil || got != "1" {
		t.Errorf("CALL one() = %q, %v; want 1", got, err)
	}
	if got, err := db.Value(t.Context(), "CALL two()"); got != "" || err == nil || !strings.Contains(err.Error(), "more than one result") {
		t.Errorf("CALL two() = %q, %v; want an error", got, err)
	}
	// No argument shows in an error.
	const secret = "E2E-Secret-PW-9q7"
	if _, err := db.Value(t.Context(), "SELECT 1 FROM kept WHERE id = ? ORDER BY", secret); err == nil || strings.Contains(err.Error(), "Secret") {
		t.Errorf("a syntax error with an argument: %v; want one without the value", err)
	}

	// An error that arrives with the rows, not with the query, is an error to
	// a check too: a false would have the step applied.
	if found, err := db.Exists(t.Context(), "SELECT (SELECT 1 UNION ALL SELECT 2)"); found || err == nil {
		t.Errorf("an error with the rows = %v, %v; want false and the error", found, err)
	}
	if err := db.Exec(t.Context(), "INSERT INTO kept VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	// MySQL quotes the value in this one too.
	if _, err := db.Value(t.Context(), "SELECT CAST(? AS JSON)", secret); err == nil || strings.Contains(err.Error(), "Secret") || !strings.Contains(err.Error(), "the rest is cut") {
		t.Errorf("an error with the rows and an argument: %v; want one without the value", err)
	}

	// parseTime gives a zero date as Go's zero time, which is no date.
	if err := db.Exec(t.Context(), "CREATE TABLE zeros (day DATE, at DATETIME, ts TIMESTAMP NULL)"); err != nil {
		t.Fatal(err)
	}
	zeros, err := db.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer zeros.Close()
	for _, stmt := range []string{"SET SESSION sql_mode = ''", "INSERT INTO zeros VALUES ('0000-00-00', '0000-00-00 00:00:00', '0000-00-00 00:00:00')"} {
		if _, err := zeros.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	parsed := openDSN(t, withParam(mytest.DSN(port, mytest.Admin, mytest.Admin), "parseTime", "true"))
	for column, want := range map[string]string{"day": "0000-00-00", "at": "0000-00-00 00:00:00", "ts": "0000-00-00 00:00:00"} {
		query := "SELECT " + column + " FROM zeros"
		if got, err := db.Value(t.Context(), query); err != nil || got != want {
			t.Errorf("text times: %s = %q, %v; want %q", query, got, err, want)
		}
		if got, err := parsed.Value(t.Context(), query); got != "" || err == nil || !strings.Contains(err.Error(), "zero date") {
			t.Errorf("parseTime: %s = %q, %v; want an error", query, got, err)
		}
	}

	// A query that waits is stopped on the server.
	holder, err := db.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(t.Context(), "LOCK TABLES kept WRITE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got, err := db.Value(ctx, "SELECT COUNT(*) FROM kept"); err == nil || got != "" {
		t.Errorf("a waiting query = %q, %v; want an error", got, err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("cancel took %v to return", elapsed)
	}
	const waiting = "SELECT COUNT(*) FROM information_schema.processlist WHERE info LIKE '%FROM kept%' AND info NOT LIKE '%processlist%'"
	var left string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if left, err = db.Value(t.Context(), waiting); err != nil || left == "0" || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || left != "0" {
		t.Errorf("statements still there after the cancel = %q, %v; want 0", left, err)
	}
	if _, err := holder.ExecContext(t.Context(), "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
}
