package main

import (
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/query"
)

// A yes in the chat becomes a decision only when whoever heard it records it:
// the capture at session end keeps remarks, never decisions (#633). Both places
// that tell an agent how to record have to say so.
func TestAgentsAreTold_ADecisionInTheChatIsRecordedOnlyByThem(t *testing.T) {
	skill, err := skillFS.ReadFile("skills/mnemos-capture/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"session start":         renderBrief(12, 3, 1, 5, query.PrecedenceTenantWins),
		"after a compaction":    captureStdout(t, func() { hookBrief(hookEvent{Source: "compact"}) }),
		"after /clear":          captureStdout(t, func() { hookBrief(hookEvent{Source: "clear"}) }),
		"skill /mnemos-capture": string(skill),
	} {
		t.Run(name, func(t *testing.T) {
			flat := strings.Join(strings.Fields(text), " ")
			for _, want := range []string{
				"decides something in the chat, even with a plain yes",
				"what was chosen, against what, and who decided",
				"Nothing else records it",
			} {
				if !strings.Contains(flat, want) {
					t.Errorf("missing %q", want)
				}
			}
		})
	}
}

// The hook answers /clear and a compaction only if Claude Code runs it then.
func TestBriefHook_IsRegisteredForEveryStart(t *testing.T) {
	specs := hookSpecsFor(map[string]bool{"brief": true})
	if len(specs) != 1 {
		t.Fatalf("want one hook, got %d", len(specs))
	}
	for _, source := range []string{"startup", "resume", "clear", "compact"} {
		if !slices.Contains(strings.Split(specs[0].Matcher, "|"), source) {
			t.Errorf("not registered for %q: %q", source, specs[0].Matcher)
		}
	}
}

// The counts are said once; after a compaction only the reminder comes back.
func TestAfterACompaction_TheCountsAreNotRepeated(t *testing.T) {
	if out := captureStdout(t, func() { hookBrief(hookEvent{Source: "compact"}) }); strings.Contains(out, "brain connected") {
		t.Errorf("repeats the brief: %s", out)
	}
}

// process_text only makes remarks, so the brief must not offer it for decisions.
func TestSessionStart_OffersOneWayToRecordADecision(t *testing.T) {
	for _, sentence := range strings.Split(renderBrief(1, 1, 0, 0, query.PrecedenceTenantWins), ".") {
		if strings.Contains(sentence, "process_text") && strings.Contains(sentence, "decision") {
			t.Errorf("offers process_text for decisions: %q", sentence)
		}
	}
}
