package mysql

import (
	"context"
	"database/sql"
	"fmt"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
)

// execer is a connection or a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// RecordOutcome writes the action, the outcome, their relationships and the link
// to the decision in one transaction.
func (r DecisionRepository) RecordOutcome(ctx context.Context, rec domain.DecisionOutcome, by domain.WrittenBy) error {
	if err := rec.Validate(); err != nil {
		return fmt.Errorf("invalid decision outcome: %w", err)
	}
	var beliefs []string
	var earlier string
	return r.change(ctx, rec.DecisionID, domain.DecisionOutcomeAttached, by,
		func(current *domain.Decision) (domain.Decision, error) {
			after, err := rec.Next(current)
			if err == nil {
				beliefs, earlier = after.Beliefs, current.OutcomeID
			}
			return after, err
		},
		func(tx *sql.Tx) error {
			if err := insertAction(ctx, tx, rec.Action); err != nil {
				return err
			}
			if err := insertOutcome(ctx, tx, rec.Outcome); err != nil {
				return err
			}
			if err := insertEntityRelationships(ctx, tx, rec.Edges(beliefs, clock.Now().UTC())); err != nil {
				return err
			}
			return r.dropOutcomeVerdict(ctx, tx, earlier)
		})
}

// dropOutcomeVerdict removes what a replaced outcome said about beliefs. It
// stays while another decision still has that outcome.
func (r DecisionRepository) dropOutcomeVerdict(ctx context.Context, tx *sql.Tx, outcomeID string) error {
	if outcomeID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM entity_relationships WHERE from_type = ? AND from_id = ? AND kind IN (?, ?)
		AND NOT EXISTS (SELECT 1 FROM decisions WHERE outcome_id = ?)`,
		domain.RelEntityOutcome, outcomeID, string(domain.RelationshipTypeValidates), string(domain.RelationshipTypeRefutes), outcomeID)
	if err != nil {
		return fmt.Errorf("drop the replaced outcome's relationships: %w", err)
	}
	return nil
}
