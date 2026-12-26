package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/testdsn"
)

// resetLeaves says for every table that reset does not empty by which word the
// help names it. An empty word is bookkeeping without text from a user.
var resetLeaves = map[string]string{
	"decisions": "decisions", "decision_beliefs": "decisions", "decision_versions": "decisions", "decision_refs": "decisions",
	"decision_ref_history": "decisions", "decision_deletions": "decisions", "claim_expectations": "decisions",
	"actions": "actions", "outcomes": "outcomes", "incidents": "incidents",
	"lessons": "lessons", "lesson_evidence": "lessons", "lesson_versions": "lessons",
	"playbooks": "playbooks", "playbook_lessons": "playbooks", "playbook_versions": "playbooks",
	"global_schemas": "shared schemas", "entities": "entities", "entity_relationships": "entities",
	"working_memory_blocks": "working memory",
	"agents":                "", "users": "", "revoked_tokens": "", "compilation_jobs": "", "cognitive_journal": "",
	"recall_exposures": "", "relate_token_state": "",
}

// Whoever empties a brain has to know what is still in it.
func TestReset_NamesWhatStays(t *testing.T) {
	_, conn := seedAuditBrain(t)
	emptied := map[string]bool{"claim_versions": true, "claim_feedback": true, "claim_tokens": true}
	for _, table := range strings.Fields(strings.Join(store.ResetStatements(func(table string) string { return table }, nil, false), " ")) {
		emptied[table] = true
	}
	for _, table := range tablesOf(t, conn) {
		word, stays := resetLeaves[table]
		switch {
		case strings.HasSuffix(table, "_fts_map"), emptied[table] && !stays:
		case !stays:
			t.Errorf("reset neither empties table %s nor is it known to stay", table)
		case !strings.Contains(resetKeeps, word):
			t.Errorf("table %s stays, and the help does not say %q", table, word)
		}
	}
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), resetKeeps) {
		t.Errorf("the README does not say what stays: %s", resetKeeps)
	}
}

// More beliefs than a statement may have values: 32,766 on SQLite, 65,535 on
// Postgres and MySQL.
func TestAudit_ExportsMoreBeliefsThanAStatementHasValues(t *testing.T) {
	const many = 70_000
	ctx := context.Background()
	ns := fmt.Sprintf("mnemos_test_%d", time.Now().UnixNano())
	id := "'cl-' || n"
	dsns := []struct{ name, dsn, id, drop string }{
		{"sqlite", "sqlite://" + filepath.Join(t.TempDir(), "many.db"), id, ""},
		{"libsql", "libsql://" + filepath.Join(t.TempDir(), "many-libsql.db"), id, ""},
	}
	if pg := os.Getenv("TEST_POSTGRES_DSN"); pg != "" {
		dsns = append(dsns, struct{ name, dsn, id, drop string }{"postgres", testdsn.WithNamespace(t, pg, ns), id, "DROP SCHEMA IF EXISTS " + ns + " CASCADE"})
	}
	if my := os.Getenv("TEST_MYSQL_DSN"); my != "" {
		dsns = append(dsns, struct{ name, dsn, id, drop string }{"mysql", testdsn.WithNamespace(t, my, ns), "CONCAT('cl-', n)", "DROP DATABASE IF EXISTS " + ns})
	}
	for _, d := range dsns {
		t.Run(d.name, func(t *testing.T) {
			conn, err := store.Open(ctx, d.dsn)
			if err != nil {
				t.Fatal(err)
			}
			db, ok := conn.Raw.(*sql.DB)
			if !ok {
				t.Fatalf("raw handle is %T", conn.Raw)
			}
			t.Cleanup(func() {
				if d.drop != "" {
					_, _ = db.ExecContext(ctx, d.drop)
				}
				_ = conn.Close()
			})
			table := "claims"
			if d.name == "postgres" {
				table = ns + ".claims"
			}
			digits := "(SELECT 0 AS d UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9)"
			insert := fmt.Sprintf(`INSERT INTO %s (id, text, type, confidence, status, created_at)
SELECT %s, 'a belief', 'fact', 0.8, 'active', '2026-12-01T09:00:00Z' FROM (
	SELECT a.d + 10*b.d + 100*c.d + 1000*e.d + 10000*f.d AS n FROM %s a, %s b, %s c, %s e, %s f) numbers WHERE n < %d`,
				table, d.id, digits, digits, digits, digits, digits, many)
			if d.name == "mysql" { // no zone in a literal there
				insert = strings.ReplaceAll(insert, "2026-12-01T09:00:00Z", "2026-12-01 09:00:00")
			}
			if _, err := db.ExecContext(ctx, insert); err != nil {
				t.Fatal(err)
			}
			expected := 0
			if conn.Expectations != nil {
				at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
				for _, claim := range []string{"cl-0", "cl-40000", "cl-69999"} {
					if err := conn.Expectations.Upsert(ctx, domain.Expectation{ClaimID: claim, Predicted: 1, Horizon: at, CreatedAt: at}); err != nil {
						t.Fatal(err)
					}
					expected++
				}
			}
			start := time.Now()
			export, err := buildAuditExport(ctx, conn, "test", auditOptions{references: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("exported %d beliefs in %v", len(export.Claims), time.Since(start))
			if len(export.Claims) != many || len(export.Expectations) != expected {
				t.Errorf("%d beliefs and %d expectations, want %d and %d", len(export.Claims), len(export.Expectations), many, expected)
			}
		})
	}
}
