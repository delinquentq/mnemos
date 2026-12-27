package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// list_decisions lists remarks of the type decision. Only query_decisions reads
// what record_decision wrote, so the brief has to use that one (#633).
func TestBriefSkill_ReadsRecordedDecisions(t *testing.T) {
	skill, err := skillFS.ReadFile("skills/mnemos-brief/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skill), "`query_decisions`") || strings.Contains(string(skill), "`list_decisions`") {
		t.Error("the brief must read recorded decisions with query_decisions, not remarks with list_decisions")
	}
}

func TestQueryDecisions_LimitKeepsTheNewest(t *testing.T) {
	t.Setenv("MNEMOS_DB_URL", "sqlite://"+filepath.Join(t.TempDir(), "brain.db"))
	ctx := context.Background()
	for _, d := range []struct{ statement, at string }{
		{"oldest", "2026-01-01T00:00:00Z"}, {"newest", "2026-03-01T00:00:00Z"}, {"middle", "2026-02-01T00:00:00Z"},
	} {
		if _, err := mcpRunRecordDecision(ctx, "tester", mcpRecordDecisionInput{Statement: d.statement, RiskLevel: "low", ChosenAt: d.at}); err != nil {
			t.Fatal(err)
		}
	}
	for limit, want := range map[int]string{0: "newest middle oldest", 2: "newest middle", 9: "newest middle oldest"} {
		out, err := mcpRunQueryDecisions(ctx, mcpQueryDecisionsInput{Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range out.Decisions {
			got = append(got, d.Statement)
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("limit %d: got %q, want %q", limit, s, want)
		}
	}
	if _, err := mcpRunQueryDecisions(ctx, mcpQueryDecisionsInput{Limit: -1}); err == nil {
		t.Error("a negative limit must be refused")
	}
}

// Who decided is of no use to a client that cannot find the field.
func TestOpenAPI_NamesEveryDecisionField(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Properties map[string]any `yaml:"properties"`
	}
	var doc struct {
		Paths map[string]struct {
			Post struct {
				RequestBody struct {
					Content map[string]struct {
						Schema schema `yaml:"schema"`
					} `yaml:"content"`
				} `yaml:"requestBody"`
			} `yaml:"post"`
		} `yaml:"paths"`
		Components struct {
			Schemas map[string]schema `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		typ  reflect.Type
		spec schema
	}{
		"reading":   {reflect.TypeFor[decisionDTO](), doc.Components.Schemas["Decision"]},
		"judging":   {reflect.TypeFor[decisionOutcomeRequest](), doc.Paths["/v1/decisions/{id}/outcome"].Post.RequestBody.Content["application/json"].Schema},
		"recording": {reflect.TypeFor[recordDecisionRequest](), doc.Paths["/v1/decisions"].Post.RequestBody.Content["application/json"].Schema},
	} {
		for _, field := range jsonFieldNames(c.typ) {
			if _, ok := c.spec.Properties[field]; !ok {
				t.Errorf("%s a decision: api/openapi.yaml does not name %q", name, field)
			}
		}
	}
}

func jsonFieldNames(typ reflect.Type) []string {
	var out []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Anonymous {
			out = append(out, jsonFieldNames(f.Type)...)
			continue
		}
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}
