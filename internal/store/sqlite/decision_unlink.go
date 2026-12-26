package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// UnlinkBelief removes the belief from every decision that names it.
func (r DecisionRepository) UnlinkBelief(ctx context.Context, claimID string, by domain.WrittenBy) error {
	ids, err := decisionIDs(r.db.QueryContext(ctx, `SELECT decision_id FROM decision_beliefs WHERE claim_id = ? ORDER BY decision_id`, claimID))
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := r.change(ctx, id, domain.DecisionRevised, by, withoutBeliefs(id, func(belief string) bool { return belief == claimID }))
		if err != nil && !errors.Is(err, domain.ErrDecisionNotFound) {
			return fmt.Errorf("unlink belief from decision %s: %w", id, err)
		}
	}
	return nil
}

func withoutBeliefs(id string, gone func(belief string) bool) func(current *domain.Decision) (domain.Decision, error) {
	return func(current *domain.Decision) (domain.Decision, error) {
		if current == nil {
			return domain.Decision{}, fmt.Errorf("decision %s %w", id, domain.ErrDecisionNotFound)
		}
		return current.WithoutBeliefs(gone), nil
	}
}

func decisionIDs(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, fmt.Errorf("list decisions that name beliefs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list decisions that name beliefs: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ResetMemory implements [ports.MemoryResetter] in one transaction.
func (r DecisionRepository) ResetMemory(ctx context.Context, keepEvents bool, by domain.WrittenBy) error {
	const attempts = 5
	var err error
	for range attempts {
		var again bool
		if again, err = r.tryReset(ctx, keepEvents, by); !again {
			return err
		}
	}
	return err
}

func (r DecisionRepository) tryReset(ctx context.Context, keepEvents bool, by domain.WrittenBy) (again bool, err error) {
	conn, err := r.overwriting(ctx)
	if err != nil {
		return false, err
	}
	defer conn.release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin reset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ids, err := decisionIDs(tx.QueryContext(ctx, `SELECT DISTINCT decision_id FROM decision_beliefs ORDER BY decision_id`))
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if again, err := r.changeIn(ctx, tx, id, domain.DecisionRevised, by, withoutBeliefs(id, func(string) bool { return true })); err != nil {
			return again, fmt.Errorf("unlink beliefs from decision %s: %w", id, err)
		}
	}
	// The table also holds the expectations of decisions, which stay.
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_expectations WHERE claim_id IN (SELECT id FROM claims)`); err != nil {
		return false, fmt.Errorf("reset expectations: %w", err)
	}
	for _, stmt := range store.ResetStatements(func(table string) string { return table }, []string{"claim_versions", "claim_feedback", "claim_tokens"}, keepEvents) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return false, fmt.Errorf("reset: %s: %w", stmt, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit reset: %w", err)
	}
	if conn.emptyLog(ctx) == domain.DeletedTextInLog {
		logsToEmpty.Store(r.db, struct{}{}) // Close tries again, and says so if that fails
	}
	return false, nil
}
