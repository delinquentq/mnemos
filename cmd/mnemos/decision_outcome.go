package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
)

const decisionOutcomeUsage = "usage: decision outcome <decision-id> --result success|failure|partial [--notes <what was seen>] [--observed-at <date>] [--replace], or decision outcome --offer"

// decisionOutcomeRequest is how a decision turned out, as a caller says it.
type decisionOutcomeRequest struct {
	Result     string             `json:"result"`
	Notes      string             `json:"notes,omitempty"`
	Metrics    map[string]float64 `json:"metrics,omitempty"`
	ObservedAt string             `json:"observed_at,omitempty"`
	Source     string             `json:"source,omitempty"`
	Replace    bool               `json:"replace,omitempty"`
}

// recordDecisionOutcome is the one way to record it, for the command line, MCP
// and REST. What the caller can correct comes back as an input error.
func recordDecisionOutcome(ctx context.Context, w *govwrite.Writer, decisionID, actor string, req decisionOutcomeRequest) (domain.DecisionOutcome, error) {
	switch domain.OutcomeResult(req.Result) {
	case domain.OutcomeResultSuccess, domain.OutcomeResultFailure, domain.OutcomeResultPartial:
	default:
		return domain.DecisionOutcome{}, userInputError(fmt.Errorf("result must be success, failure or partial, not %q", req.Result))
	}
	observed, err := parseTimeArg(req.ObservedAt)
	if err != nil {
		return domain.DecisionOutcome{}, userInputError(fmt.Errorf("observed at: %w", err))
	}
	actionID, err := newID("ac_")
	if err != nil {
		return domain.DecisionOutcome{}, fmt.Errorf("generate action id: %w", err)
	}
	outcomeID, err := newID("oc_")
	if err != nil {
		return domain.DecisionOutcome{}, fmt.Errorf("generate outcome id: %w", err)
	}
	source := req.Source
	if source == "" {
		source = "push"
	}
	rec := domain.DecisionOutcome{
		DecisionID: decisionID,
		Replace:    req.Replace,
		Action: domain.Action{
			ID: actionID, Kind: domain.ActionKindCustom, Subject: "decision:" + decisionID, Actor: actor, At: observed,
			Metadata: map[string]string{"decision_id": decisionID}, CreatedBy: actor,
		},
		Outcome: domain.Outcome{
			ID: outcomeID, ActionID: actionID, Result: domain.OutcomeResult(req.Result), Metrics: req.Metrics,
			Notes: req.Notes, ObservedAt: observed, Source: source, CreatedBy: actor,
		},
	}
	if err := rec.Validate(); err != nil {
		return domain.DecisionOutcome{}, userInputError(err)
	}
	return rec, w.DecisionOutcome(ctx, rec)
}

func mcpRecordDecisionOutcome(ctx context.Context, actor string, input mcpRecordOutcomeInput) (mcpRecordOutcomeOutput, error) {
	// The action belongs to no run, so a token limited to runs may not write it.
	if err := enforceRunScope(ctx, ""); err != nil {
		return mcpRecordOutcomeOutput{}, err
	}
	w, err := openWriter(ctx)
	if err != nil {
		return mcpRecordOutcomeOutput{}, err
	}
	defer closeWriter(w)
	rec, err := recordDecisionOutcome(ctx, w, input.DecisionID, actor, decisionOutcomeRequest{
		Result: input.Result, Notes: input.Notes, Metrics: input.Metrics, ObservedAt: input.ObservedAt, Source: input.Source, Replace: input.Replace,
	})
	switch {
	case errors.Is(err, domain.ErrDecisionNotFound):
		return mcpRecordOutcomeOutput{}, userInputError(fmt.Errorf("there is no decision %s", input.DecisionID))
	case errors.Is(err, domain.ErrDecisionHasOutcome):
		return mcpRecordOutcomeOutput{}, userInputError(fmt.Errorf("decision %s already has an outcome; give replace to replace it, the earlier one stays in its history", input.DecisionID))
	case err != nil:
		return mcpRecordOutcomeOutput{}, err
	}
	return mcpRecordOutcomeOutput{ID: rec.Outcome.ID, ActionID: rec.Action.ID, Result: input.Result, DecisionID: rec.DecisionID}, nil
}

// makeDecisionOutcomeHandler serves POST /v1/decisions/{id}/outcome and answers
// with the decision.
func makeDecisionOutcomeHandler(mem mnemos.Memory, gw *govwrite.Writer, decisionID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		gw, mem := scopedWriter(r.Context(), gw), scopedMem(r.Context(), mem)
		if !requireScope(w, r, domain.ScopeClaimsWrite) || memUnavailable(w, mem) {
			return
		}
		if gw == nil {
			writeError(w, http.StatusServiceUnavailable, "writer unavailable")
			return
		}
		if len(requestAllowedRuns(r.Context())) > 0 {
			writeError(w, http.StatusForbidden, "a token limited to runs cannot record the outcome of a decision")
			return
		}
		var req decisionOutcomeRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
		_, err := recordDecisionOutcome(r.Context(), gw, decisionID, actorFromContext(r.Context()), req)
		var stored mnemos.Decision
		if err == nil {
			stored, err = mem.GetDecision(r.Context(), decisionID)
		}
		switch {
		case errors.Is(err, domain.ErrDecisionNotFound):
			writeError(w, http.StatusNotFound, "there is no decision "+decisionID)
		case errors.Is(err, domain.ErrDecisionHasOutcome):
			writeError(w, http.StatusConflict, "the decision already has an outcome; set replace to replace it, the earlier one stays in its history")
		case isUserInputError(err):
			writeError(w, http.StatusBadRequest, err.Error())
		case err != nil:
			writeInternalError(w, "record decision outcome", err)
		default:
			writeJSON(w, http.StatusOK, decisionToDTO(stored))
		}
	}
}

func parseDecisionOutcomeArgs(args []string) (id string, req decisionOutcomeRequest, err error) {
	for i := 0; i < len(args); i++ {
		target := map[string]*string{"--result": &req.Result, "--notes": &req.Notes, "--observed-at": &req.ObservedAt}[args[i]]
		switch {
		case target != nil:
			if i+1 >= len(args) {
				return "", req, errorf("%s requires a value", args[i])
			}
			i++
			*target = args[i]
		case args[i] == "--replace":
			req.Replace = true
		case strings.HasPrefix(args[i], "-"):
			return "", req, errorf("unknown flag %q", args[i])
		case id == "":
			id = args[i]
		default:
			return "", req, errorf("unexpected argument %q", args[i])
		}
	}
	if id == "" || req.Result == "" {
		return "", req, errors.New(decisionOutcomeUsage)
	}
	return id, req, nil
}

func handleDecisionOutcome(ctx context.Context, args []string, actor string) {
	if len(args) == 1 && args[0] == "--offer" {
		handleDecisionOffer(ctx)
		return
	}
	id, req, err := parseDecisionOutcomeArgs(args)
	if err != nil {
		exitWithMnemosError(false, NewUserError("%v", err))
		return
	}
	w, err := openWriter(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeWriter(w)
	rec, err := recordDecisionOutcome(ctx, w, id, actor, req)
	switch {
	case errors.Is(err, domain.ErrDecisionNotFound):
		exitWithMnemosError(false, NewUserError("there is no decision %s", id))
	case errors.Is(err, domain.ErrDecisionHasOutcome):
		exitWithMnemosError(false, NewUserError("decision %s already has an outcome; --replace replaces it, the earlier one stays in decision history", id))
	case isUserInputError(err):
		exitWithMnemosError(false, NewUserError("%v", err))
	case err != nil:
		exitWithMnemosError(false, NewSystemError(err, "record the outcome"))
	default:
		emitJSON(map[string]string{
			"decision_id": id, "outcome_id": rec.Outcome.ID, "result": req.Result,
			"observed_at": rec.Outcome.ObservedAt.Format(time.RFC3339),
		})
	}
}
