package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var composeFiles = []string{
	"benchmarks/docker-compose.yml",
	"deploy/playground/docker-compose.yml",
	"test/integration/docker-compose.yml",
}

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// A signing key in the repository is known to everyone who can read it, also
// when only a test uses it. The stack gets a fresh one on every run.
func TestNoSigningKeyIsWrittenDown(t *testing.T) {
	fixed := regexp.MustCompile(`MNEMOS_JWT_SECRET["']?\s*[:=]\s*["']?[0-9a-fA-F]{16,}`)
	for _, name := range append([]string{".github/workflows/integration.yml"}, composeFiles...) {
		if m := fixed.FindString(readRepoFile(t, name)); m != "" {
			t.Errorf("%s holds a fixed signing key", name)
		}
	}
}

// A default version is never moved along, so it ends up starting an old
// Mnemos without saying so.
func TestComposeFilesNameNoDefaultVersion(t *testing.T) {
	def := regexp.MustCompile(`mnemos:\d[^\s"}]*|\$\{MNEMOS_(TAG|IMAGE):-[^}]*\}`)
	for _, name := range composeFiles {
		if m := def.FindString(readRepoFile(t, name)); m != "" {
			t.Errorf("%s starts an old version by default: %s", name, m)
		}
	}
}
