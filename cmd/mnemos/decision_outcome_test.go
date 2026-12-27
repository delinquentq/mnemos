package main

import (
	"context"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/client"
	"go.klarlabs.de/mnemos/internal/domain"
)

// How a decision turned out is recorded in one step, by the same rules on the
// REST API with its client and over MCP.
func TestDecisionOutcome_SameOnEverySurface(t *testing.T) {
	f := newBindingFixture(t)
	ctx := t.Context()
	rest := f.client(t, domain.ScopeClaimsWrite)
	surfaces := map[string]func(id, result, notes string, replace bool) error{
		"REST and client": func(id, result, notes string, replace bool) error {
			_, err := rest.RecordDecisionOutcome(ctx, id, client.DecisionOutcomeRequest{Result: result, Notes: notes, Replace: replace})
			return err
		},
		"MCP": func(id, result, notes string, replace bool) error {
			_, err := mcpRunRecordOutcome(ctx, "", mcpRecordOutcomeInput{DecisionID: id, Result: result, Notes: notes, Replace: replace})
			return err
		},
	}
	for name, record := range surfaces {
		t.Run(name, func(t *testing.T) {
			d, err := mcpRunRecordDecision(ctx, "", mcpRecordDecisionInput{Statement: "ship it", RiskLevel: "low"})
			if err != nil {
				t.Fatal(err)
			}
			actions, _ := f.conn.Actions.CountAll(ctx)
			for _, c := range []struct{ id, result, want string }{
				{d.ID, "", "result"}, {d.ID, "great", "result"}, {d.ID, "unknown", "result"}, {"dc_none", "success", "dc_none"},
			} {
				if err := record(c.id, c.result, "", false); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%q for %s: error %v, want one that names %q", c.result, c.id, err, c.want)
				}
			}
			if after, _ := f.conn.Actions.CountAll(ctx); after != actions {
				t.Errorf("a refused outcome left %d actions behind", after-actions)
			}
			if err := record(d.ID, "success", "no restart in 30 minutes", false); err != nil {
				t.Fatal(err)
			}
			first := outcomeOf(t, f, d.ID)
			if first.Result != domain.OutcomeResultSuccess || first.Notes != "no restart in 30 minutes" {
				t.Errorf("stored %+v", first)
			}
			if err := record(d.ID, "failure", "", false); err == nil || !strings.Contains(err.Error(), "replace") {
				t.Errorf("a second outcome: %v, want a refusal that names replace", err)
			}
			if err := record(d.ID, "failure", "came back", true); err != nil {
				t.Fatal(err)
			}
			if second := outcomeOf(t, f, d.ID); second.ID == first.ID || second.Result != domain.OutcomeResultFailure {
				t.Errorf("not replaced: %+v", second)
			}
		})
	}
}

func outcomeOf(t *testing.T, f bindingFixture, decision string) domain.Outcome {
	t.Helper()
	ctx := context.Background()
	d, err := f.conn.Decisions.GetByID(ctx, decision)
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.conn.Outcomes.GetByID(ctx, d.OutcomeID)
	if err != nil {
		t.Fatalf("outcome %q of %s: %v", d.OutcomeID, decision, err)
	}
	return o
}

// An action or a decision, never both and never neither.
func TestRecordOutcomeMCP_NeedsOneSubject(t *testing.T) {
	newBindingFixture(t)
	for name, in := range map[string]mcpRecordOutcomeInput{
		"neither":                    {Result: "success"},
		"both":                       {Result: "success", ActionID: "ac_1", DecisionID: "dc_1"},
		"replace without a decision": {Result: "success", ActionID: "ac_1", Replace: true},
	} {
		if _, err := mcpRunRecordOutcome(t.Context(), "", in); err == nil || !isUserInputError(err) {
			t.Errorf("%s: %v, want an input error", name, err)
		}
	}
}

// A token without the scope may not judge a decision.
func TestDecisionOutcome_NeedsTheScope(t *testing.T) {
	f := newBindingFixture(t)
	if _, err := f.client(t, domain.ScopeEventsWrite).RecordDecisionOutcome(t.Context(), "dc_1", client.DecisionOutcomeRequest{Result: "success"}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("got %v, want 403", err)
	}
}

func TestDecisionOutcome_Command(t *testing.T) {
	run := commandRunner(t)
	if _, msg, code := run("decision", "record", "--id", "dc-1", "--statement", "s"); code != 0 {
		t.Fatal(msg)
	}
	for _, args := range [][]string{
		{"dc-1"}, {"dc-1", "--result"}, {"dc-1", "--result", ""}, {"dc-1", "--result", "great"}, {"--result", "success"},
		{"dc-none", "--result", "success"}, {"dc-1", "--result", "success", "--nonsense"},
	} {
		if out, msg, code := run(append([]string{"decision", "outcome"}, args...)...); code != int(ExitUsage) {
			t.Errorf("decision outcome %v: exit %d, %s %s; want a usage error", args, code, out, msg)
		}
	}
	if out, msg, code := run("decision", "outcome", "dc-1", "--result", "success", "--notes", "held"); code != 0 || !strings.Contains(out, `"dc-1"`) || !strings.Contains(out, "oc_") {
		t.Errorf("exit %d: %s %s", code, out, msg)
	}
	if _, msg, code := run("decision", "outcome", "dc-1", "--result", "failure"); code != int(ExitUsage) || !strings.Contains(msg, "--replace") {
		t.Errorf("exit %d, %s; want a refusal that names --replace", code, msg)
	}
	if _, msg, code := run("decision", "outcome", "dc-1", "--result", "failure", "--replace"); code != 0 {
		t.Errorf("exit %d, %s", code, msg)
	}
	if out, _, _ := run("decision", "history", "dc-1"); strings.Count(out, "outcome_attached") != 2 {
		t.Errorf("history: %s", out)
	}
}
