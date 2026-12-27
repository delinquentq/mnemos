package docs

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
)

// mnemos.dev belongs to somebody else. A guide that names it sends the
// reader's requests, tokens included, to a stranger. Examples use the names
// reserved for them, such as example.com.
func TestNothingPointsToAForeignDomain(t *testing.T) {
	out, err := exec.Command("git", "-C", filepath.Join("..", ".."), "grep", "-nI", "-F", "mnemos.dev", "--",
		".", ":!test/docs/domain_test.go").CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		t.Errorf("names a domain that is not ours:\n%s", out)
	case errors.As(err, &exit) && exit.ExitCode() == 1: // nothing found
	default:
		t.Fatalf("git grep: %v\n%s", err, out)
	}
}
