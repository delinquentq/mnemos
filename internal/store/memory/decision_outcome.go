package memory

import (
	"context"
	"fmt"
	"slices"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
)

// RecordOutcome writes the action, the outcome, their relationships and the link
// to the decision under one lock, after everything has been checked.
func (r DecisionRepository) RecordOutcome(_ context.Context, rec domain.DecisionOutcome, by domain.WrittenBy) error {
	if err := rec.Validate(); err != nil {
		return fmt.Errorf("invalid decision outcome: %w", err)
	}
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	current := r.currentLocked(rec.DecisionID)
	after, err := rec.Next(current)
	if err != nil {
		return err
	}
	edges := rec.Edges(after.Beliefs, clock.Now().UTC())
	for _, e := range edges {
		if err := e.Validate(); err != nil {
			return fmt.Errorf("invalid entity_relationship: %w", err)
		}
	}
	earlier := current.OutcomeID
	if err := r.changeLocked(current, after, domain.DecisionOutcomeAttached, by); err != nil {
		return err
	}
	if _, exists := r.state.actions[rec.Action.ID]; !exists {
		r.state.actions[rec.Action.ID] = storedActionFromDomain(rec.Action)
		r.state.actionOrder = append(r.state.actionOrder, rec.Action.ID)
	}
	if _, exists := r.state.outcomes[rec.Outcome.ID]; !exists {
		r.state.outcomes[rec.Outcome.ID] = storedOutcomeFromDomain(rec.Outcome)
		r.state.outcomeOrder = append(r.state.outcomeOrder, rec.Outcome.ID)
	}
	r.dropOutcomeVerdictLocked(earlier)
	return EntityRelationshipRepository(r).upsertLocked(edges)
}

// dropOutcomeVerdictLocked removes what a replaced outcome said about beliefs.
// It stays while another decision still has that outcome.
func (r DecisionRepository) dropOutcomeVerdictLocked(outcomeID string) {
	if outcomeID == "" {
		return
	}
	for _, d := range r.state.decisions {
		if d.OutcomeID == outcomeID {
			return
		}
	}
	for key, id := range r.state.entityRelKey {
		if key.FromType != domain.RelEntityOutcome || key.FromID != outcomeID ||
			(key.Kind != string(domain.RelationshipTypeValidates) && key.Kind != string(domain.RelationshipTypeRefutes)) {
			continue
		}
		delete(r.state.entityRels, id)
		delete(r.state.entityRelKey, key)
		r.state.entityRelOrder = slices.DeleteFunc(r.state.entityRelOrder, func(other string) bool { return other == id })
	}
}
