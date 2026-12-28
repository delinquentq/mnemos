package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// callers are the files that tell a reader, or a test outside the normal gate,
// which address to call. docs/adr and the changelog are history,
// docs/notes holds working notes.
var callers = []string{
	"README.md", "SLO.md", "Roadmap.md", "client", "deploy", "docs", "docs/notes/launch", "docs-site/docs", "examples", "test/integration",
}

// otherAddresses are lines that name an address this server does not answer,
// on purpose. Each part must still stand in the file.
var otherAddresses = map[string][]string{
	"README.md":                         {"`/v1/events`,", "`/v1/claims` and `/v1/relationships` were renamed in place"},
	"docs-site/docs/api.md":             {"`/v1/events`, `/v1/claims`", "and `/v1/relationships` were **renamed", "| `/v1/events` |", "| `/v1/claims` |", "| `/v1/relationships` |"},
	"docs-site/docs/sdks/python.md":     {"renamed `/v1/events`"},
	"docs-site/docs/sdks/typescript.md": {"renamed `/v1/events`"},
	"docs/reference/capabilities.md":    {"| http-lite |"}, // the embeddable handler of package http
	"docs/telemetry.md":                 {"telemetry.example.com"},
	"test/integration/README.md":        {"chronos `POST"},
	"test/integration/smoke_test.go":    {"chronosBaseURL()"},
}

var address = regexp.MustCompile(`(/api|mnemos)?(/v1/[a-z][a-zA-Z0-9_/{}.-]*)`)

// named is the address a match stands for, without the full stop of a sentence.
func named(match string) string { return strings.TrimRight(match, ".") }

// Every address the documents, the client and the smoke test name must be one
// the server registers, so a rename fails here and not at a reader's or in the
// weekly integration run. Below a resource (/v1/beliefs/{id}/…) the handler
// itself decides, so only the resource is checked there.
func TestDocumentedAddressesAreServed(t *testing.T) {
	_, conn := openTestStore(t)
	routes := newServerRoutes(conn, nil, nil)
	served := func(path string) bool {
		_, pattern := routes.Handler(httptest.NewRequest(http.MethodGet, path, nil))
		return pattern != "/"
	}
	if !served("/v1/episodes") || served("/v1/events") || served(named("/v1/metrics/")) || !served(named("/v1/metrics.")) {
		t.Fatal("the check cannot tell a served address from an unknown one")
	}
	root, checked := filepath.Join("..", ".."), 0
	check := func(file string) {
		raw, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range otherAddresses[file] {
			if !strings.Contains(string(raw), part) {
				t.Errorf("%s: no line with %q any more; remove it from otherAddresses", file, part)
			}
		}
	lines:
		for i, line := range strings.Split(string(raw), "\n") {
			for _, part := range otherAddresses[file] {
				if strings.Contains(line, part) {
					continue lines
				}
			}
			for _, match := range address.FindAllStringSubmatch(line, -1) {
				if match[1] != "" { // another service's API, or the proto package
					continue
				}
				checked++
				if path := named(match[2]); !served(path) {
					t.Errorf("%s:%d: the server has no %s", file, i+1, path)
				}
			}
		}
	}
	for _, caller := range callers {
		err := filepath.WalkDir(filepath.Join(root, caller), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			file, _ := filepath.Rel(root, path)
			file = filepath.ToSlash(file)
			if entry.IsDir() {
				if file == "docs/adr" || file == "docs/notes" || entry.Name() == "node_modules" || entry.Name() == "__pycache__" {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			switch filepath.Ext(file) {
			case ".md", ".html", ".go", ".py", ".sh", ".yml", ".yaml", ".conf", ".ts":
				check(file)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 100 {
		t.Errorf("only %d addresses found; does the check still read the documents?", checked)
	}
}
