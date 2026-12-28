//go:build unix

package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The playground's compose file makes one token at the start, with shell
// commands in the image. They run here as they are written, and the server
// has to accept what comes out (#661).
func TestPlayground_ItsTokenOpensTheServer(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "playground", "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Services map[string]struct {
			Entrypoint []string `yaml:"entrypoint"`
			Command    []string `yaml:"command"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	mint := file.Services["token-mint"]
	if len(mint.Entrypoint) == 0 || len(mint.Command) != 1 {
		t.Fatalf("token-mint is not one shell script: %+v", mint)
	}

	bin := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(bin, "mnemos"), ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	f := newBindingFixture(t)
	home := t.TempDir()
	// macOS ignores TMPDIR, so this puts the step's folder where it can be seen.
	mktemp := "#!/bin/sh\nexec /usr/bin/mktemp -d \"$HOME/tmp.XXXXXX\"\n"
	if err := os.WriteFile(filepath.Join(bin, "mktemp"), []byte(mktemp), 0o700); err != nil { //nolint:gosec // a program has to be executable
		t.Fatal(err)
	}
	script := strings.ReplaceAll(mint.Command[0], "$$", "$") // compose's way to write a dollar sign
	cmd := exec.CommandContext(t.Context(), mint.Entrypoint[0], append(mint.Entrypoint[1:], script)...)
	cmd.Dir = home
	// Only what the image has: mnemos, a shell and the system's own programs.
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home, "MNEMOS_JWT_SECRET=" + os.Getenv("MNEMOS_JWT_SECRET")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("token-mint: %v\n%s", err, out)
	}
	if left, err := filepath.Glob(filepath.Join(home, "tmp.*")); err != nil || len(left) > 0 {
		t.Errorf("the step leaves its folder behind: %v (%v)", left, err)
	}
	token, err := os.ReadFile(filepath.Join(home, "playground.jwt"))
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"with the playground's token": {strings.TrimSpace(string(token)), http.StatusOK},
		"without one":                 {"", http.StatusUnauthorized},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.rest.URL+"/v1/episodes?run_id=playground-demo", nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%s: status %d, want %d", name, res.StatusCode, tc.want)
		}
	}
}
