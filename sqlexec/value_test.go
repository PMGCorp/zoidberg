//go:build integration

package sqlexec

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/sqlstep"
)

// Every form of one value, and every way there is none, against PostgreSQL.
func TestValue(t *testing.T) {
	db := startPostgres(t)
	if err := db.Exec(t.Context(), "CREATE TABLE kept (id int)"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ query, want string }{
		{"SELECT 3", "3"},
		{"SELECT 0", "0"},
		{"SELECT 9223372036854775807", "9223372036854775807"},
		{"SELECT 12.5000::numeric(10,4)", "12.5000"},
		{"SELECT 100000000000000000000::numeric", "100000000000000000000"},
		{"SELECT 1000000::float8", "1000000"},
		{"SELECT 0.0000001::float8", "0.0000001"},
		{"SELECT 16777216::float4", "16777216"},
		{"SELECT 0.1::float4", "0.1"},
		{"SELECT 'NaN'::float8", "NaN"},
		{"SELECT 'žluť 日本'::text", "žluť 日本"},
		{"SELECT ''", ""},
		{"SELECT true", "true"},
		{"SELECT TIMESTAMP '2026-01-02 03:04:05.5'", "2026-01-02 03:04:05.5"},
		{"SELECT DATE '2026-01-02'", "2026-01-02"},
		{"SELECT TIME '03:04:05'", "03:04:05"},
		{"SELECT INTERVAL '90 seconds'", "00:01:30"},
	} {
		if got, err := db.Value(t.Context(), tt.query); err != nil || got != tt.want {
			t.Errorf("%s = %q, %v; want %q", tt.query, got, err, tt.want)
		}
	}
	// A moment comes back in this machine's zone, with its offset.
	at, err := db.Value(t.Context(), "SELECT TIMESTAMPTZ '2026-01-02 03:04:05+02'")
	if got, perr := time.Parse(time.RFC3339, at); err != nil || perr != nil || !got.Equal(time.Date(2026, 1, 2, 1, 4, 5, 0, time.UTC)) {
		t.Errorf("timestamptz = %q, %v", at, err)
	}
	if got, err := db.Value(t.Context(), "SELECT $1::int + 1", 41); err != nil || got != "42" {
		t.Errorf("with an argument = %q, %v; want 42", got, err)
	}
	for _, tt := range []struct {
		query string
		is    error
		says  string
	}{
		{"SELECT 1 FROM kept", sqlstep.ErrNoRow, ""},
		{"SELECT NULL", sqlstep.ErrNull, ""},
		{"SELECT NULL::float8", sqlstep.ErrNull, ""},
		// PostgreSQL's replica lag on a server that isn't a replica.
		{"SELECT EXTRACT(EPOCH FROM now() - pg_last_xact_replay_timestamp())", sqlstep.ErrNull, ""},
		{"SELECT * FROM (VALUES (1), (2)) v", nil, "more than one row"},
		{"SELECT 1, 2", nil, "2 columns"},
		{"SELECT FROM pg_roles", nil, "0 columns"},
		{`SELECT '\xff00'::bytea`, nil, "isn't UTF-8"},
		{"SELECT 1/0", nil, "division by zero"},
		{"SELECT n / (n - 2) FROM generate_series(1, 3) n", nil, "division by zero"},
		{"CREATE ROLE sneaky", nil, "read-only transaction"},
	} {
		got, err := db.Value(t.Context(), tt.query)
		if err == nil || got != "" || tt.is != nil && !errors.Is(err, tt.is) || !strings.Contains(err.Error(), tt.says) {
			t.Errorf("%s = %q, %v; want %v %s", tt.query, got, err, tt.is, tt.says)
		}
	}

	// A query that waits is cancelled on the server.
	holder, err := db.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if _, err := holder.ExecContext(t.Context(), "LOCK TABLE kept IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got, err := db.Value(ctx, "SELECT count(*) FROM kept"); err == nil || got != "" {
		t.Errorf("a waiting query = %q, %v; want an error", got, err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("cancel took %v to return", elapsed)
	}
	if got, err := db.Value(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock'"); err != nil || got != "0" {
		t.Errorf("statements still waiting after the cancel = %q, %v; want 0", got, err)
	}
}
