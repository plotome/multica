package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Exercise the real migration and hook in an isolated PostgreSQL schema.
func TestPendingChatQuestionsRepairsInterruptedIndex(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	schema := createScratchSchema(t, ctx, openTestPool(t), "pending_questions_")
	pool := openTestPoolWithSearchPath(t, schema)
	if _, err := pool.Exec(ctx, "CREATE TABLE chat_message (chat_session_id uuid, created_at timestamptz, question_card jsonb)"); err != nil {
		t.Fatal(err)
	}
	const index = "idx_chat_message_pending_questions"
	const version = "1079_chat_pending_questions"
	path := filepath.Join("..", "..", "migrations", version+".up.sql")
	build, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// A concurrent build installs the catalog entry before waiting for writers.
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if _, err := writer.Exec(ctx, "LOCK TABLE chat_message IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	builder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := builder.Hijack()
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "SET statement_timeout = '2s'"); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, string(build))
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("expected interrupted build, got %v", err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertIndexValidity(t, pool, schema, index, false)
	opts := runOptions{
		Direction: "up", Files: []string{path},
		SchemaMigrationsTable: schema + ".schema_migrations",
		AdvisoryLockKey:       int64(rand.Uint64()&0x7fffffffffffffff) | 1,
		Hooks:                 preMigrationHooks,
	}
	if err := runMigrations(ctx, pool, opts); err != nil {
		t.Fatal(err)
	}
	assertIndexReadyAndValid(t, pool, schema, index, true)
	// A retry after a successful build but before recording the version must
	// keep the valid index in place.
	oid := func() uint32 {
		var id uint32
		if err := pool.QueryRow(ctx, "SELECT to_regclass($1)::oid", index).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	repaired := oid()
	if tag, err := pool.Exec(ctx, "DELETE FROM schema_migrations WHERE version=$1", version); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expected one migration record, got %v (%v)", tag, err)
	}
	if err := runMigrations(ctx, pool, opts); err != nil {
		t.Fatal(err)
	}
	if oid() != repaired {
		t.Fatal("retry replaced a valid index")
	}
}
