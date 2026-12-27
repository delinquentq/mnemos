package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The browser page shows text from the brain, which anyone who can write an
// episode chooses. It must reach the page as text, so the only HTML the script
// may set is the empty string that clears an element.
func TestWebPageNeverInsertsHTML(t *testing.T) {
	src, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`innerHTML\s*\+?=\s*([^;\n]+)`).FindAllStringSubmatch(string(src), -1) {
		if v := strings.TrimSpace(m[1]); v != "''" && v != `""` {
			t.Errorf("app.js inserts HTML: %s", m[0])
		}
	}
	for _, sink := range []string{"outerHTML", "insertAdjacentHTML", "document.write"} {
		if strings.Contains(string(src), sink) {
			t.Errorf("app.js uses %s", sink)
		}
	}
}
