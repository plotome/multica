package main

import (
	"context"
	"strings"
	"testing"
)

// The drop refuses to discard a row, retries after a run that stopped before
// recording it, and its rollback restores what 641 and 642 created.
func TestForkUpdateRolloutRetirement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	schema := createScratchSchema(t, ctx, openTestPool(t), "fork_update_rollout_")
	pool := openTestPoolWithSearchPath(t, schema)
	run := func(direction string, versions ...string) error {
		t.Helper()
		return runMigrations(ctx, pool, runOptions{
			Direction:             direction,
			Files:                 realMigrationFiles(t, versions, direction),
			SchemaMigrationsTable: schema + ".schema_migrations",
			Hooks:                 hooksForDirection(direction),
		})
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	tableExists := func() bool {
		t.Helper()
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('fork_update_rollout') IS NOT NULL`).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return exists
	}
	const (
		index  = "1075_fork_update_rollout_rollback_idx"
		drop   = "1076_drop_fork_update_rollout"
		insert = `INSERT INTO fork_update_rollout(workspace_id,digest,sequence,body,revision) VALUES(md5('ws')::uuid,'d',1,'{}',1)`
	)

	if err := run("up", "641_fork_update_rollout", "642_fork_update_rollout_identity"); err != nil {
		t.Fatal(err)
	}
	exec(insert)
	if err := run("up", index, drop); err == nil || !strings.Contains(err.Error(), "fork_update_rollout is not empty") {
		t.Fatalf("drop with a row present = %v, want a refusal", err)
	}
	assertMigrationVersionRecorded(t, ctx, pool, schema, drop, false)
	assertIndexValidity(t, pool, schema, "fork_update_rollout_identity", true)

	exec(`DELETE FROM fork_update_rollout`)
	if err := run("up", index, drop); err != nil {
		t.Fatal(err)
	}
	if tableExists() {
		t.Fatal("fork_update_rollout survived the drop")
	}
	exec(`DELETE FROM schema_migrations WHERE version='` + drop + `'`)
	if err := run("up", drop); err != nil {
		t.Fatalf("retry after an unrecorded drop: %v", err)
	}

	if err := run("down", drop, index); err != nil {
		t.Fatal(err)
	}
	assertIndexValidity(t, pool, schema, "fork_update_rollout_identity", true)
	exec(insert)
	if _, err := pool.Exec(ctx, insert); err == nil {
		t.Fatal("rollback lost the unique workspace and digest index")
	}
}
