package grpc_test

import (
	"context"
	"testing"

	"go.klarlabs.de/mnemos/internal/domain"
	mnemosv1 "go.klarlabs.de/mnemos/proto/gen/mnemos/v1"
)

// The recorder of an action, an outcome and a decision is the token's subject.
// A created_by in the message is ignored, as it is for incidents: a caller that
// could name its own author could write under somebody else's identity.
func TestGRPC_RecorderComesFromTheToken(t *testing.T) {
	client, conn, issuer := startAuthServer(t)
	ctx := bearerCtx(t, mintToken(t, issuer, []string{domain.ScopeClaimsWrite}, nil))
	const other = "usr_somebody_else"

	if _, err := client.AppendActions(ctx, &mnemosv1.AppendActionsRequest{Actions: []*mnemosv1.Action{
		{Id: "ac-1", Kind: "deploy", Subject: "checkout", Actor: "release-bot", CreatedBy: other},
	}}); err != nil {
		t.Fatalf("AppendActions: %v", err)
	}
	if _, err := client.AppendOutcomes(ctx, &mnemosv1.AppendOutcomesRequest{Outcomes: []*mnemosv1.Outcome{
		{Id: "oc-1", ActionId: "ac-1", Result: "success", CreatedBy: other},
	}}); err != nil {
		t.Fatalf("AppendOutcomes: %v", err)
	}
	if _, err := client.AppendDecisions(ctx, &mnemosv1.AppendDecisionsRequest{Decisions: []*mnemosv1.Decision{
		{Id: "dc-1", Statement: "ship it", RiskLevel: "low", CreatedBy: other},
	}}); err != nil {
		t.Fatalf("AppendDecisions: %v", err)
	}

	action, err := conn.Actions.GetByID(context.Background(), "ac-1")
	if err != nil {
		t.Fatalf("get action: %v", err)
	}
	outcome, err := conn.Outcomes.GetByID(context.Background(), "oc-1")
	if err != nil {
		t.Fatalf("get outcome: %v", err)
	}
	decision, err := conn.Decisions.GetByID(context.Background(), "dc-1")
	if err != nil {
		t.Fatalf("get decision: %v", err)
	}
	for kind, got := range map[string]string{
		"action": action.CreatedBy, "outcome": outcome.CreatedBy, "decision": decision.CreatedBy,
	} {
		if got != "agent-1" {
			t.Errorf("%s recorded by %q, want the token subject agent-1", kind, got)
		}
	}
	if action.Actor != "release-bot" {
		t.Errorf("action actor = %q, want the reported release-bot", action.Actor)
	}
}
