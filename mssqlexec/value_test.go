//go:build integration

package mssqlexec

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/sqlstep"
)

// Every form of one value, and every way there is none, against SQL Server.
func TestValue(t *testing.T) {
	_, db := startDB(t)
	if err := db.Exec(t.Context(), "CREATE TABLE kept (id int)"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ query, want string }{
		{"SELECT 3", "3"},
		{"SELECT 0", "0"},
		{"SELECT CAST(9223372036854775807 AS bigint)", "9223372036854775807"},
		{"SELECT CAST(12.5 AS decimal(10,4))", "12.5000"},
		{"SELECT CAST(100000000000000000000 AS decimal(30,0))", "100000000000000000000"},
		{"SELECT CAST(12.5 AS money)", "12.5000"},
		{"SELECT CAST(1000000 AS float)", "1000000"},
		{"SELECT CAST(0.0000001 AS float)", "0.0000001"},
		{"SELECT CAST(16777216 AS real)", "16777216"},
		{"SELECT CAST(0.1 AS real)", "0.1"},
		{"SELECT N'žluť 日本'", "žluť 日本"},
		{"SELECT ''", ""},
		{"SELECT CAST(1 AS bit)", "true"},
		{"SELECT CAST('2026-01-02T03:04:05.5' AS datetime2)", "2026-01-02 03:04:05.5"},
		{"SELECT CAST('2026-01-02T03:04:05' AS datetime)", "2026-01-02 03:04:05"},
		{"SELECT CAST('2026-01-02T03:04:05+02:00' AS datetimeoffset)", "2026-01-02T03:04:05+02:00"},
		{"SELECT CAST('2026-01-02' AS date)", "2026-01-02"},
		{"SELECT CAST('03:04:05' AS time)", "03:04:05"},
	} {
		if got, err := db.Value(t.Context(), tt.query); err != nil || got != tt.want {
			t.Errorf("%s = %q, %v; want %q", tt.query, got, err, tt.want)
		}
	}
	if got, err := db.Value(t.Context(), "SELECT @p1 + 1", 41); err != nil || got != "42" {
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
		{"SELECT 1; SELECT 2", nil, "more than one result"},
		{"SELECT id FROM kept; SELECT 2", nil, "more than one result"},
		{"DECLARE @n int = 1", nil, "0 columns"},
		{"SELECT NEWID()", nil, "UNIQUEIDENTIFIER value"},
		{"SELECT CAST(0xFF00 AS varbinary(2))", nil, "isn't UTF-8"},
		{"SELECT 1/0", nil, "zero"},
		// An error after the first row isn't lost.
		{"SELECT 1; SELECT 1/0", nil, "zero"},
		// What a value's query commits stays, and it is an error.
		{"COMMIT; SELECT 1", nil, "transaction ended"},
	} {
		got, err := db.Value(t.Context(), tt.query)
		t.Logf("%s: %v", tt.query, err)
		if err == nil || got != "" || tt.is != nil && !errors.Is(err, tt.is) || !strings.Contains(err.Error(), tt.says) {
			t.Errorf("%s = %q, %v; want %v %s", tt.query, got, err, tt.is, tt.says)
		}
	}
	// A write is rolled back.
	got, err := db.Value(t.Context(), "INSERT INTO kept OUTPUT inserted.id VALUES (7)")
	if err != nil || got != "7" {
		t.Errorf("an insert that returns its row = %q, %v; want 7", got, err)
	}
	if got, err := db.Value(t.Context(), "SELECT COUNT(*) FROM kept"); err != nil || got != "0" {
		t.Errorf("rows after it = %q, %v; want 0", got, err)
	}
	// No argument shows in an error.
	const secret = "E2E-Secret-PW-9q7"
	if _, err := db.Value(t.Context(), "SELECT CAST(@p1 AS int)", secret); err == nil || strings.Contains(err.Error(), "Secret") {
		t.Errorf("a conversion error: %v; want one without the value", err)
	}

	// A query that waits is stopped on the server.
	holder, err := db.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if _, err := holder.ExecContext(t.Context(), "SELECT 1 FROM kept WITH (TABLOCKX, HOLDLOCK)"); err != nil {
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
	if got, err := db.Value(t.Context(), "SELECT COUNT(*) FROM sys.dm_exec_requests WHERE wait_type LIKE 'LCK%' AND database_id = DB_ID()"); err != nil || got != "0" {
		t.Errorf("statements still waiting after the cancel = %q, %v; want 0", got, err)
	}
}
