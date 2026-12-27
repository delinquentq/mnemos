package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

func seedAuditBrain(t *testing.T) (string, *store.Conn) {
	t.Helper()
	ctx := context.Background()
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "audit.db")
	conn, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	seedEventConn(t, conn, "ev1", "r", "the cache is slow", "in1", `{}`, at)
	seedClaimConn(t, conn, "cl1", "the cache is slow", "fact", "active", 0.8, at)
	must(conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl1", EventID: "ev1"}}))
	must(conn.Actions.Append(ctx, domain.Action{ID: "ac1", Kind: "deploy", Subject: "checkout", At: at, CreatedAt: at}))
	must(conn.Outcomes.Append(ctx, domain.Outcome{ID: "oc1", ActionID: "ac1", Result: "success", ObservedAt: at, CreatedAt: at}))
	by := domain.WrittenBy{Kind: domain.WriterConfiguredUser, ID: "usr_1"}
	d := domain.Decision{
		ID: "dc1", Statement: "keep the cache", Plan: "raise its size", Reasoning: "cheapest", RiskLevel: domain.RiskLevelLow,
		Beliefs: []string{"cl1"}, Alternatives: []string{"remove it"}, ChosenAt: at, CreatedBy: "usr_1", CreatedAt: at,
		Scope: domain.Scope{Service: "checkout", Env: "production", Team: "payments"}, DecidedBy: domain.DecidedBy{Kind: domain.WriterPerson, Name: "Felix"},
	}
	must(conn.Decisions.Append(ctx, d, by))
	d.Statement = "raise the cache size"
	must(conn.Decisions.Append(ctx, d, by))
	must(conn.Decisions.AttachOutcome(ctx, "dc1", "oc1", by))
	must(conn.Expectations.Upsert(ctx, domain.Expectation{ClaimID: domain.DecisionExpectationKey("dc1"), Predicted: 300, Tolerance: 50, Horizon: at, CreatedAt: at}))
	must(conn.Expectations.Upsert(ctx, domain.Expectation{ClaimID: "cl1", Predicted: 7, Horizon: at, CreatedAt: at}))
	kept, gone := domain.Reference{Kind: domain.ReferencePullRequest, Ref: "o/r#12"}, domain.Reference{Kind: domain.ReferenceTask, Ref: "o/r#3"}
	must(conn.DecisionRefs.Add(ctx, "dc1", []domain.Reference{kept, gone}, domain.ReferenceGiven, by))
	must(conn.DecisionRefs.Remove(ctx, "dc1", gone, by))
	return dsn, conn
}

func auditJSON(t *testing.T, conn *store.Conn, opts auditOptions) map[string]any {
	t.Helper()
	export, err := buildAuditExport(context.Background(), conn, "brain", opts)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Whoever keeps the export as a copy used to lose every decision (#637).
func TestAudit_HoldsDecisionsWithEverythingThatBelongsToThem(t *testing.T) {
	dsn, conn := seedAuditBrain(t)
	export := auditJSON(t, conn, auditOptions{references: true})

	counts := export["counts"].(map[string]any)
	for _, kind := range []string{"decisions", "actions", "outcomes", "expectations"} {
		if n := len(export[kind].([]any)); n != 1 || counts[kind] != float64(1) {
			t.Errorf("%s: %d in the export, counted %v, want 1", kind, n, counts[kind])
		}
	}
	got := export["decisions"].([]any)[0].(map[string]any)
	history, links := got["history"].([]any), got["reference_history"].([]any)
	if len(history) != 3 || history[0].(map[string]any)["state"].(map[string]any)["statement"] != "keep the cache" {
		t.Errorf("history: %v, want three states, the first with the first text", history)
	}
	if len(links) != 3 {
		t.Errorf("link history: %v, want two given and one removed", links)
	}

	// The rest is what REST returns for it, field by field.
	mem, err := mnemos.New(mnemos.WithStorage(dsn), mnemos.WithPassiveMode())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mem.Close() })
	d, err := mem.GetDecision(context.Background(), "dc1")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusOK, decisionToDTO(d))
	var want map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &want); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"plan", "reasoning", "beliefs", "alternatives", "outcome_id", "expectation", "references", "decided_by", "service", "recorded_by"} {
		if want[field] == nil {
			t.Errorf("the test's decision has no %s, so nothing is compared", field)
		}
	}
	delete(got, "history")
	delete(got, "reference_history")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the export's decision differs from REST's:\n got %v\nwant %v", got, want)
	}
}

// A link can name a private repository (ADR 0051, section 10).
func TestAudit_NoReferencesLeavesEveryLinkOut(t *testing.T) {
	_, conn := seedAuditBrain(t)
	export := auditJSON(t, conn, auditOptions{})
	raw, _ := json.Marshal(export)
	if strings.Contains(string(raw), "o/r#") {
		t.Errorf("a link is left in the export: %s", raw)
	}
	if !strings.Contains(string(raw), "raise the cache size") {
		t.Error("the decision itself is missing")
	}
	if export["references_left_out"] != true {
		t.Error("the file does not say that the links were left out")
	}
}

// auditCovers says for each table where its content is: a field of the export,
// or a kind in auditLeftOut. "index" is a table mnemos builds from others.
var auditCovers = map[string]string{
	"events": "episodes", "claims": "beliefs", "claim_evidence": "evidence", "relationships": "associations", "embeddings": "embeddings",
	"decisions": "decisions", "decision_beliefs": "decisions", "decision_versions": "decisions", "decision_refs": "decisions",
	"decision_ref_history": "decisions", "actions": "actions", "outcomes": "outcomes", "claim_expectations": "expectations",

	"claim_versions": "belief history", "claim_status_history": "belief history", "claim_validity_history": "belief history",
	"claim_credit_history": "belief history", "claim_trust_input_history": "belief history", "claim_feedback": "belief history",
	"closed_claim_evidence": "belief history", "closed_relationships": "belief history",
	"entities": "entities", "claim_entities": "entities", "entity_relationships": "entities",
	"lessons": "schemas and reflexes", "lesson_evidence": "schemas and reflexes", "lesson_versions": "schemas and reflexes",
	"playbooks": "schemas and reflexes", "playbook_lessons": "schemas and reflexes", "playbook_versions": "schemas and reflexes",
	"global_schemas": "schemas and reflexes", "incidents": "incidents",
	"event_dependencies": "episode links and pending references", "event_dependency_history": "episode links and pending references",
	"pending_references":    "episode links and pending references",
	"working_memory_blocks": "working memory", "cognitive_journal": "journal and recall log", "recall_exposures": "journal and recall log",
	"compilation_jobs": "journal and recall log", "users": "users, agents and tokens", "agents": "users, agents and tokens",
	"revoked_tokens": "users, agents and tokens", "decision_deletions": "decision deletions",

	"claim_tokens": "index", "relate_token_state": "index", "events_fts_map": "index", "claims_fts_map": "index",
}

// The next table somebody adds must not go missing the way decisions did.
func TestAudit_EveryTableIsExportedOrNamed(t *testing.T) {
	_, conn := seedAuditBrain(t)
	export := auditJSON(t, conn, auditOptions{embeddings: true, references: true})
	named := map[string]bool{"index": true}
	for _, l := range export["left_out"].([]any) {
		kind := l.(map[string]any)["kind"].(string)
		named[kind] = false
		if !strings.Contains(auditUsage(), kind) {
			t.Errorf("the help does not name %q", kind)
		}
	}
	for field := range export {
		named[field] = true
	}
	named["embeddings"] = true // absent while there are none
	used := map[string]bool{}
	for _, table := range tablesOf(t, conn) {
		where, ok := auditCovers[table]
		if !ok {
			t.Errorf("table %s is neither exported nor named as left out", table)
			continue
		}
		if _, ok := named[where]; !ok {
			t.Errorf("table %s: the export neither has nor names %q", table, where)
		}
		used[where] = true
	}
	for _, l := range auditLeftOut {
		if !used[l.Kind] {
			t.Errorf("left out %q stands for no table", l.Kind)
		}
	}
}

func tablesOf(t *testing.T, conn *store.Conn) []string {
	t.Helper()
	raw, ok := conn.Raw.(*sql.DB)
	if !ok {
		t.Fatalf("raw handle is %T", conn.Raw)
	}
	rows, err := raw.QueryContext(context.Background(), `SELECT name FROM sqlite_master WHERE type = 'table'
		AND name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name NOT GLOB '*_fts' AND name NOT GLOB '*_fts_[cdi]*'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil || len(out) < 30 {
		t.Fatalf("%d tables, %v", len(out), err)
	}
	return out
}
