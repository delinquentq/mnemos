package govwrite

import (
	"context"
	"fmt"

	axidomain "go.klarlabs.de/axi/domain"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

type decisionOutcomeInput struct {
	Record domain.DecisionOutcome
	By     domain.WrittenBy
}

type decisionOutcomeExecutor struct{ conn *store.Conn }

// Execute writes the outcome with its action and the link to the decision, and
// records an evidence row.
func (e decisionOutcomeExecutor) Execute(ctx context.Context, input any, _ axidomain.CapabilityInvoker) (axidomain.ExecutionResult, []axidomain.EvidenceRecord, error) {
	in, ok := payload[decisionOutcomeInput](input)
	if !ok {
		return axidomain.ExecutionResult{}, nil, fmt.Errorf("record_decision_outcome: unexpected input %T", input)
	}
	if err := e.conn.Decisions.RecordOutcome(ctx, in.Record, in.By); err != nil {
		return axidomain.ExecutionResult{}, nil, err
	}
	id := in.Record.DecisionID
	return axidomain.ExecutionResult{Data: id, Summary: fmt.Sprintf("recorded the outcome of decision %s", id)},
		ev("mnemos.write.decision_outcome", map[string]any{
			"decision_id": id, "outcome_id": in.Record.Outcome.ID, "result": string(in.Record.Outcome.Result),
		}), nil
}

// DecisionOutcome records how a decision turned out, in one step: the action,
// its outcome and the link to the decision are written together or not at all.
func (w *Writer) DecisionOutcome(ctx context.Context, rec domain.DecisionOutcome) error {
	_, err := dispatch[string](ctx, w, actionDecisionOutcome, decisionOutcomeInput{
		Record: rec, By: attribution.From(ctx, rec.Outcome.CreatedBy),
	})
	return err
}
