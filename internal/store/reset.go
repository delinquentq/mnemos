package store

// ResetStatements returns the deletes that empty a brain of its beliefs, their
// associations and embeddings and, unless keepEvents is set, its episodes, in
// the order foreign keys ask for. They belong into one transaction, after the
// decisions have let go of their beliefs.
//
// name turns a table into what a statement calls it. extra are tables about
// beliefs that only this backend has.
func ResetStatements(name func(table string) string, extra []string, keepEvents bool) []string {
	tables := []string{
		"relationships", "closed_relationships", "embeddings", "claim_entities",
		"claim_evidence", "closed_claim_evidence", "claim_status_history", "claim_validity_history",
		"claim_credit_history", "claim_trust_input_history",
	}
	tables = append(append(tables, extra...), "claims")
	if !keepEvents {
		tables = append(tables, "event_dependencies", "event_dependency_history", "pending_references", "events")
	}
	out := make([]string, 0, len(tables))
	for _, table := range tables {
		out = append(out, "DELETE FROM "+name(table))
	}
	return out
}
