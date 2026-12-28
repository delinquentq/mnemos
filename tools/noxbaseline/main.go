// Command noxbaseline rewrites .nox/baseline.json to exactly the current findings
// of a nox scan: it drops entries whose finding is gone, adds new ones and keeps
// each surviving entry's original record. Findings that share a fingerprint get
// one entry each. What blocks a push is decided by nox ci-gate, not here.
//
// It is run by scripts/nox-gate.sh, which pins the nox binary; fingerprints
// are only comparable when produced by the same nox version.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"
)

type finding struct {
	RuleID      string
	Severity    string
	Fingerprint string
	Location    struct {
		FilePath string
	}
}

type entry struct {
	Fingerprint string `json:"fingerprint"`
	RuleID      string `json:"rule_id"`
	FilePath    string `json:"file_path"`
	Severity    string `json:"severity"`
	Reason      string `json:"reason,omitempty"`
	Owner       string `json:"owner,omitempty"`
	CreatedAt   string `json:"created_at"`
}

type baseline struct {
	SchemaVersion string  `json:"schema_version"`
	Entries       []entry `json:"entries"`
}

func main() {
	findingsPath := flag.String("findings", "", "nox findings.json")
	baselinePath := flag.String("baseline", ".nox/baseline.json", "baseline file")
	flag.Parse()
	if err := run(*findingsPath, *baselinePath); err != nil {
		fmt.Fprintln(os.Stderr, "noxbaseline:", err)
		os.Exit(1)
	}
}

func run(findingsPath, baselinePath string) error {
	findings, err := readFindings(findingsPath)
	if err != nil {
		return err
	}
	base, err := readBaseline(baselinePath)
	if err != nil {
		return err
	}
	return writeBaseline(baselinePath, rebase(base, findings, time.Now().UTC()))
}

// rebase returns a baseline holding one entry per current finding: the
// existing entry where there is one, a new entry stamped now otherwise.
func rebase(base baseline, findings []finding, now time.Time) baseline {
	old := map[string][]entry{}
	for _, e := range base.Entries {
		old[e.Fingerprint] = append(old[e.Fingerprint], e)
	}
	out := baseline{SchemaVersion: base.SchemaVersion}
	for _, f := range findings {
		e := entry{Fingerprint: f.Fingerprint, RuleID: f.RuleID, FilePath: f.Location.FilePath,
			Severity: f.Severity, CreatedAt: now.Format(time.RFC3339Nano)}
		if kept := old[f.Fingerprint]; len(kept) > 0 {
			e, old[f.Fingerprint] = kept[0], kept[1:]
		}
		out.Entries = append(out.Entries, e)
	}
	sort.SliceStable(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if a.FilePath != b.FilePath {
			return a.FilePath < b.FilePath
		}
		if a.RuleID != b.RuleID {
			return a.RuleID < b.RuleID
		}
		return a.Fingerprint < b.Fingerprint
	})
	return out
}

func readFindings(path string) ([]finding, error) {
	data, err := os.ReadFile(path) //nolint:gosec // operator-supplied scan output path
	if err != nil {
		return nil, err
	}
	var doc struct {
		Findings []finding `json:"findings"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return doc.Findings, nil
}

func readBaseline(path string) (baseline, error) {
	var b baseline
	data, err := os.ReadFile(path) //nolint:gosec // operator-supplied baseline path
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(data, &b); err != nil {
		return b, fmt.Errorf("%s: %w", path, err)
	}
	return b, nil
}

func writeBaseline(path string, b baseline) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}
