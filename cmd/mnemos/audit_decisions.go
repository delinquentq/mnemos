package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// auditDecisionDTO is a decision as GET /v1/decisions/{id} returns it, with its
// history.
type auditDecisionDTO struct {
	decisionDTO
	// History is every state the decision has had, oldest first.
	History []decisionVersionDTO `json:"history,omitempty"`
	// ReferenceHistory is every change to its links, oldest first.
	ReferenceHistory []decisionReferenceChangeDTO `json:"reference_history,omitempty"`
}

// auditLeftOutDTO names something a brain stores and the export does not hold.
type auditLeftOutDTO struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// auditLeftOut is what no export holds. The export carries the list and the
// help prints it: a file that looks complete and is not costs somebody their
// data (#637). TestAudit_EveryTableIsExportedOrNamed fails for a table that is
// neither exported nor covered here.
var auditLeftOut = []auditLeftOutDTO{
	{"belief history", "earlier wordings, status, validity and trust of a belief, and feedback on it"},
	{"entities", "names found in the text; `mnemos extract-entities` finds them again"},
	{"schemas and reflexes", "learned from the rest; consolidation can learn them again"},
	{"incidents", "read them with GET /v1/incidents"},
	{"episode links and pending references", "which episode depends on another"},
	{"working memory", "an agent's notes for its current task"},
	{"journal and recall log", "what learning and recall did over time"},
	{"users, agents and tokens", "who may use this brain; a copy for others must not hold it"},
	{"decision deletions", "that a decision was deleted, by whom and when: `mnemos decision history --deletions`"},
}

// loadDecisionsForAudit returns every decision with its beliefs, expected
// outcome, links and history. withReferences false leaves the links and their
// history out.
func loadDecisionsForAudit(ctx context.Context, conn *store.Conn, withReferences bool) ([]auditDecisionDTO, error) {
	all, err := conn.Decisions.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	read, err := decisionread.Read(ctx, conn, all, time.Now().UTC(), nil)
	if err != nil {
		return nil, err
	}
	out := make([]auditDecisionDTO, 0, len(read))
	for _, d := range read {
		history, err := decisionHistoryOf(ctx, conn, d.ID)
		if err != nil {
			return nil, fmt.Errorf("history of %s: %w", d.ID, err)
		}
		item := auditDecisionDTO{decisionDTO: readDecisionToDTO(d), History: history.Versions, ReferenceHistory: history.References}
		if !withReferences {
			item.References, item.ReferenceHistory = nil, nil
		}
		out = append(out, item)
	}
	return out, nil
}

// readDecisionToDTO is decisionToDTO for a decision read from the store
// directly. A test compares the two.
func readDecisionToDTO(d decisionread.Decision) decisionDTO {
	dto := decisionDTO{
		ID: d.ID, Statement: d.Statement, Plan: d.Plan, Reasoning: d.Reasoning, RiskLevel: string(d.RiskLevel),
		Beliefs: d.Beliefs, Alternatives: d.Alternatives, OutcomeID: d.OutcomeID, ChosenAt: rfc3339OrEmpty(d.ChosenAt),
	}
	at := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return rfc3339OrEmpty(*t)
	}
	if e := d.Expectation; e != nil {
		dto.Expectation = &decisionOutcomeDTO{
			Predicted: e.Predicted, Tolerance: e.Tolerance, Horizon: at(e.Horizon), Observed: e.Observed, Overdue: e.Overdue,
		}
	}
	writer := func(w *decisionread.Writer) *decisionWriterDTO {
		if w == nil {
			return nil
		}
		by := decisionWriterDTO(*w)
		return &by
	}
	dto.decisionOriginDTO = decisionOriginDTO{
		DecidedBy: d.DecidedBy, StatedBy: writer(d.StatedBy), RecordedAt: at(d.RecordedAt),
		OutcomeBy: writer(d.OutcomeBy), OutcomeAt: at(d.OutcomeAt), Versions: d.Versions,
		Service: d.Scope.Service, Env: d.Scope.Env, Team: d.Scope.Team,
	}
	if d.Versions > 0 {
		dto.RecordedBy = writer(&d.RecordedBy)
	}
	for _, r := range d.References {
		dto.References = append(dto.References, decisionReferenceDTO{
			Kind: r.Kind, Ref: r.Ref, Origin: r.Origin, By: decisionWriterDTO(r.By), At: rfc3339OrEmpty(r.At),
		})
	}
	return dto
}

func loadActionsForAudit(ctx context.Context, conn *store.Conn) ([]actionDTO, error) {
	all, err := conn.Actions.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]actionDTO, 0, len(all))
	for _, a := range all {
		out = append(out, actionToDTO(a))
	}
	return out, nil
}

func loadOutcomesForAudit(ctx context.Context, conn *store.Conn) ([]outcomeDTO, error) {
	all, err := conn.Outcomes.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]outcomeDTO, 0, len(all))
	for _, o := range all {
		out = append(out, outcomeToDTO(o))
	}
	return out, nil
}

// loadExpectationsForAudit returns the expectations on beliefs. Those of
// decisions are part of the decision.
func loadExpectationsForAudit(ctx context.Context, conn *store.Conn, beliefs []claimDTO) ([]expectationDTO, error) {
	out := []expectationDTO{}
	if conn.Expectations == nil {
		return out, nil
	}
	ids := make([]string, 0, len(beliefs))
	for _, b := range beliefs {
		ids = append(ids, b.ID)
	}
	all, err := conn.Expectations.ListByClaimIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, e := range all {
		if !domain.IsDecisionExpectationKey(e.ClaimID) {
			out = append(out, expectationToDTO(e))
		}
	}
	return out, nil
}

// auditUsage is the part of `mnemos --help` about the export.
func auditUsage() string {
	return `  audit [--include-embeddings]         Export knowledge as JSON: episodes, beliefs, evidence, associations,
        [--no-references]              decisions with links and history, actions, outcomes and expectations.
                                       --no-references leaves the links out, for a file that goes to somebody else.
                                       Not a backup (copy the database for that). Left out: ` + auditLeftOutSummary() + "\n"
}

// auditLeftOutSummary is one line for the terminal.
func auditLeftOutSummary() string {
	kinds := make([]string, 0, len(auditLeftOut))
	for _, l := range auditLeftOut {
		kinds = append(kinds, l.Kind)
	}
	return strings.Join(kinds, "; ")
}
