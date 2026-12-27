package autoedge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
)

var errStore = errors.New("store unavailable")

// Stores that fail at one place and leave the rest to the real one.
type failingOutcomes struct{ ports.OutcomeRepository }

func (failingOutcomes) GetByID(context.Context, string) (domain.Outcome, error) {
	return domain.Outcome{}, errStore
}

type failingDecisions struct{ ports.DecisionRepository }

func (failingDecisions) ListBeliefs(context.Context, string) ([]string, error) { return nil, errStore }

// recordingEdges counts the writes and can refuse them.
type recordingEdges struct {
	ports.EntityRelationshipRepository
	writes int
	err    error
}

func (e *recordingEdges) Upsert(_ context.Context, _ []domain.EntityRelationship) error {
	e.writes++
	return e.err
}

func TestOnOutcomeAppended_NothingToSayAndErrors(t *testing.T) {
	for name, c := range map[string]struct {
		outcome domain.Outcome
		err     error
		writes  int
	}{
		"no action id":        {domain.Outcome{ID: "oc_1"}, nil, 0},
		"the store refuses":   {domain.Outcome{ID: "oc_1", ActionID: "ac_1"}, errStore, 1},
		"an outcome's action": {domain.Outcome{ID: "oc_1", ActionID: "ac_1"}, nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			edges := &recordingEdges{err: c.err}
			if err := OnOutcomeAppended(context.Background(), edges, c.outcome, "alice"); !errors.Is(err, c.err) {
				t.Errorf("got %v, want %v", err, c.err)
			}
			if edges.writes != c.writes {
				t.Errorf("%d writes, want %d", edges.writes, c.writes)
			}
		})
	}
}

func TestOnDecisionOutcomeAttached_NothingToSayAndErrors(t *testing.T) {
	conn := openConn(t)
	ctx := context.Background()
	at := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	if err := conn.Claims.Upsert(ctx, []domain.Claim{{
		ID: "cl_1", Text: "it holds", Type: domain.ClaimTypeFact, Confidence: 0.7,
		Status: domain.ClaimStatusActive, CreatedAt: at, ValidFrom: at,
	}}); err != nil {
		t.Fatal(err)
	}
	for id, beliefs := range map[string][]string{"dc_with": {"cl_1"}, "dc_without": nil} {
		d := domain.Decision{ID: id, Statement: "s", RiskLevel: domain.RiskLevelLow, Beliefs: beliefs, ChosenAt: at}
		if err := conn.Decisions.Append(ctx, d, domain.WrittenBy{Kind: domain.WriterPerson, ID: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	for id, result := range map[string]domain.OutcomeResult{"oc_success": domain.OutcomeResultSuccess, "oc_partial": domain.OutcomeResultPartial} {
		if err := conn.Outcomes.Append(ctx, domain.Outcome{ID: id, ActionID: "ac_1", Result: result, ObservedAt: at}); err != nil {
			t.Fatal(err)
		}
	}

	for name, c := range map[string]struct {
		decisions         ports.DecisionRepository
		outcomes          ports.OutcomeRepository
		decision, outcome string
		refuse            error  // what the edge store answers
		wantErr           string // part of the error that names the failed step
		writes            int
	}{
		"no outcome id":             {conn.Decisions, conn.Outcomes, "dc_with", "", nil, "", 0},
		"no beliefs":                {conn.Decisions, conn.Outcomes, "dc_without", "oc_success", nil, "", 0},
		"a partial outcome":         {conn.Decisions, conn.Outcomes, "dc_with", "oc_partial", nil, "", 0},
		"a success with a belief":   {conn.Decisions, conn.Outcomes, "dc_with", "oc_success", nil, "", 1},
		"the outcome is unreadable": {conn.Decisions, failingOutcomes{conn.Outcomes}, "dc_with", "oc_success", nil, "load outcome", 0},
		"beliefs are unreadable":    {failingDecisions{conn.Decisions}, conn.Outcomes, "dc_with", "oc_success", nil, "list beliefs", 0},
		"the store refuses":         {conn.Decisions, conn.Outcomes, "dc_with", "oc_success", errStore, "store unavailable", 1},
	} {
		t.Run(name, func(t *testing.T) {
			edges := &recordingEdges{err: c.refuse}
			err := OnDecisionOutcomeAttached(ctx, c.decisions, c.outcomes, edges, c.decision, c.outcome, "alice")
			if c.wantErr == "" && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if c.wantErr != "" && (!errors.Is(err, errStore) || !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("got %v, want the store's error naming %q", err, c.wantErr)
			}
			if edges.writes != c.writes {
				t.Errorf("%d writes, want %d", edges.writes, c.writes)
			}
		})
	}
}
