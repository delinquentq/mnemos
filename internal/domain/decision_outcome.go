package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrDecisionHasOutcome is returned when a decision already has an outcome and
// replacing it was not asked for.
var ErrDecisionHasOutcome = errors.New("already has an outcome")

// DecisionOutcome is how a decision turned out, written in one step: the action
// that carried it out, the outcome of that action, and the link to the decision.
type DecisionOutcome struct {
	DecisionID string
	Action     Action
	Outcome    Outcome
	// Replace allows an outcome that is already there to be replaced. The
	// earlier one stays in the decision's versions.
	Replace bool
}

// Validate refuses what would leave a half-told outcome behind.
func (o DecisionOutcome) Validate() error {
	if strings.TrimSpace(o.DecisionID) == "" {
		return errors.New("decision id is required")
	}
	if err := o.Action.Validate(); err != nil {
		return err
	}
	if err := o.Outcome.Validate(); err != nil {
		return err
	}
	if o.Outcome.Result == OutcomeResultUnknown {
		return errors.New("the result of a decision must be success, failure or partial; leave the outcome out while it is not known")
	}
	if o.Outcome.ActionID != o.Action.ID {
		return fmt.Errorf("outcome %s belongs to action %q, not to %q", o.Outcome.ID, o.Outcome.ActionID, o.Action.ID)
	}
	return nil
}

// Next returns the decision with this outcome.
func (o DecisionOutcome) Next(current *Decision) (Decision, error) {
	if current == nil {
		return Decision{}, fmt.Errorf("decision %s %w", o.DecisionID, ErrDecisionNotFound)
	}
	if current.OutcomeID != "" && !o.Replace {
		return Decision{}, fmt.Errorf("decision %s %w: %s", o.DecisionID, ErrDecisionHasOutcome, current.OutcomeID)
	}
	after := *current
	after.OutcomeID = o.Outcome.ID
	return after, nil
}

// Edges returns the relationships that belong to the outcome.
func (o DecisionOutcome) Edges(beliefs []string, at time.Time) []EntityRelationship {
	return append(OutcomeActionEdges(o.Outcome, o.Outcome.CreatedBy, at), OutcomeBeliefEdges(o.Outcome, beliefs, o.Outcome.CreatedBy, at)...)
}

// OutcomeActionEdges connects an outcome with its action, in both directions.
func OutcomeActionEdges(o Outcome, actor string, at time.Time) []EntityRelationship {
	if o.ActionID == "" {
		return nil
	}
	return []EntityRelationship{
		newEdge(RelationshipTypeActionOf, RelEntityAction, o.ActionID, RelEntityOutcome, o.ID, actor, at),
		newEdge(RelationshipTypeOutcomeOf, RelEntityOutcome, o.ID, RelEntityAction, o.ActionID, actor, at),
	}
}

// OutcomeBeliefEdges says what an outcome means for the beliefs under a
// decision: a success validates them, a failure refutes them, and a partial or
// unknown one says nothing.
func OutcomeBeliefEdges(o Outcome, beliefs []string, actor string, at time.Time) []EntityRelationship {
	var kind RelationshipType
	switch o.Result {
	case OutcomeResultSuccess:
		kind = RelationshipTypeValidates
	case OutcomeResultFailure:
		kind = RelationshipTypeRefutes
	default:
		return nil
	}
	out := make([]EntityRelationship, 0, len(beliefs))
	for _, belief := range beliefs {
		out = append(out, newEdge(kind, RelEntityOutcome, o.ID, RelEntityClaim, belief, actor, at))
	}
	return out
}

// newEdge derives the id from what the edge says, which is unique in every
// store, so that writing it twice is writing it once.
func newEdge(kind RelationshipType, fromType, from, toType, to, actor string, at time.Time) EntityRelationship {
	sum := sha256.Sum256([]byte(strings.Join([]string{string(kind), fromType, from, toType, to}, "\x00")))
	return EntityRelationship{
		ID: "er_" + hex.EncodeToString(sum[:8]), Kind: kind,
		FromID: from, FromType: fromType, ToID: to, ToType: toType, CreatedAt: at, CreatedBy: actor,
	}
}
