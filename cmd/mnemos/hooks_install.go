package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Claude Code settings.json hook installation. We merge Mnemos hook entries
// into the target settings file idempotently, preserving every other key, and
// back up the original before writing.

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

type hookMatcher struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

// hookSpec describes one hook we install: the event it binds to, an optional
// matcher, the `mnemos hook <name>` sub-command it runs, and the wall-clock
// timeout Claude Code should allow it.
type hookSpec struct {
	Event   string // e.g. "UserPromptSubmit"
	Matcher string // optional; "" fires on all
	Sub     string // "recall" | "brief" | "capture"
	Timeout int    // seconds; must exceed the hook's own internal budget
}

// Hook timeouts, in seconds. Claude Code applies a 60s default when a hook
// omits one, which is *below* what `hook capture` budgets itself
// (defaultCaptureBudget, plus a 20s float-back) — so an unset timeout meant
// Claude Code SIGKILLed capture mid-pipeline and the session's knowledge was
// lost ("Hook cancelled"). Each
// value sits above the corresponding hook's internal context budget so the
// hook's own graceful, fail-open timeout is what actually governs; Claude
// Code's kill is only a last-resort backstop.
const (
	recallHookTimeout = 15 // hookRecall budgets 12s
	briefHookTimeout  = 25 // hookBrief budgets 10s + 8s doc sync-back
	// captureHookTimeout is the DEFAULT SessionEnd hook timeout: the default
	// capture budget (240s) plus the 20s float-back and a little slack. It is
	// the floor, not the value — captureHookTimeoutFor() raises it to track a
	// configured MNEMOS_CAPTURE_TIMEOUT.
	captureHookTimeout = 300
	// captureHookHeadroom is what the hook needs beyond the extraction budget
	// itself: the 20s opt-in float-back plus slack for process startup.
	captureHookHeadroom = 60 * time.Second
	// Stop/PreCompact only fork a detached worker and exit, so this bounds a
	// spawn rather than extraction. It fires after every assistant response,
	// so it must never be something the user can feel.
	incrementalHookTimeout = 5
)

// captureHookTimeoutFor returns the Claude Code hook timeout to install for
// SessionEnd capture, sized to the budget capture will actually use.
//
// This has to track the configuration rather than be a constant. The docs tell
// users raising MNEMOS_CAPTURE_TIMEOUT (capture.timeout) for a slow local model
// to re-run `mnemos init` so the hook timeout widens to match — but the timeout
// was hardcoded at 300s, so re-running init changed nothing and Claude Code
// still SIGKILLed capture at 300s, mid-pipeline, losing the whole session. That
// is the exact "Hook cancelled" regression this file was written to fix,
// reachable again through configuration.
func captureHookTimeoutFor(budget time.Duration) int {
	needed := int((budget + captureHookHeadroom).Seconds())
	if needed < captureHookTimeout {
		return captureHookTimeout
	}
	return needed
}

// hookSpecsFor returns the hook specs for the selected behaviors.
// behaviors is a set of "recall" | "brief" | "capture".
func hookSpecsFor(behaviors map[string]bool) []hookSpec {
	var specs []hookSpec
	if behaviors["recall"] {
		specs = append(specs, hookSpec{Event: "UserPromptSubmit", Sub: "recall", Timeout: recallHookTimeout})
	}
	if behaviors["brief"] {
		specs = append(specs, hookSpec{Event: "SessionStart", Matcher: "startup|resume|clear|compact", Sub: "brief", Timeout: briefHookTimeout})
	}
	if behaviors["capture"] {
		// The strategy decides how much capture machinery gets installed.
		// `off` installs none; `end` installs only the SessionEnd capture (the
		// original behavior, and the right one for a fast hosted model, where
		// per-turn capture would mean an API call per turn); `incremental`
		// adds Stop and PreCompact, which a slow local model needs because it
		// cannot extract a whole transcript in one request.
		switch captureStrategy() {
		case captureOff:
			// no capture hooks
		case captureIncremental:
			specs = append(specs,
				hookSpec{Event: "SessionEnd", Sub: "capture", Timeout: captureHookTimeoutFor(captureBudget())},
				// Both only spawn a detached worker and return, so their
				// timeout covers a fork, not extraction.
				hookSpec{Event: "Stop", Sub: "capture-incremental", Timeout: incrementalHookTimeout},
				hookSpec{Event: "PreCompact", Sub: "capture-incremental", Timeout: incrementalHookTimeout},
			)
		default: // captureAtEnd
			specs = append(specs, hookSpec{Event: "SessionEnd", Sub: "capture", Timeout: captureHookTimeoutFor(captureBudget())})
		}
	}
	return specs
}

// shellWord matches one word as shQuote writes it: quoted, or free of every
// character it would have quoted. An operator therefore ends the word, so a
// longer command line never passes for ours.
const shellWord = `(?:'[^']*'|\\'|[^ \t\n'"\\$\x60&|;<>()*?\[\]#~])+`

// ourCommand is the only form init has ever written (buildHookCommand).
var ourCommand = regexp.MustCompile(`^\s*(` + shellWord + `) hook ` +
	`(?:recall|brief|capture|capture-incremental|stop|pre-compact|prompt-submitted|session-start|session-end)` +
	`(?: --db ` + shellWord + `)?\s*$`)

// isMnemosHookCommand reports whether a settings command string is one we own,
// so re-running init replaces our entries instead of duplicating them. It has to
// run mnemos (or bin, the binary doing the install) and nothing else: another
// program's "hook brief", or our command inside a longer line, is not ours.
func isMnemosHookCommand(cmd, bin string) bool {
	m := ourCommand.FindStringSubmatch(cmd)
	if m == nil {
		return false
	}
	program := strings.ReplaceAll(strings.ReplaceAll(m[1], `'\''`, "\x00"), "'", "")
	program = strings.ReplaceAll(program, "\x00", "'")
	name := program[strings.LastIndexAny(program, `/\`)+1:]
	return program == bin || strings.TrimSuffix(name, ".exe") == "mnemos"
}

// buildHookCommand renders the shell command a hook runs. When inlineDSN is
// set (local SQLite/in-memory), it pins the brain via --db so the hook targets
// the same knowledge base regardless of the directory Claude Code launches it
// from. For credentialed DSNs it omits --db and lets the hook discover the DSN
// from the 0600 config file, keeping the secret out of settings.json.
func buildHookCommand(bin, dsn, sub string, inlineDSN bool) string {
	if inlineDSN {
		return fmt.Sprintf("%s hook %s --db %s", shQuote(bin), sub, shQuote(dsn))
	}
	return fmt.Sprintf("%s hook %s", shQuote(bin), sub)
}

// installHooks merges the given specs into settingsPath, replacing any prior
// Mnemos entries. It backs up the existing file first. Returns the backup path
// (empty if the file was newly created). inlineDSN pins the DSN into the hook
// command for credential-free backends; otherwise hooks discover it from the
// config file.
func installHooks(settingsPath, bin, dsn string, specs []hookSpec, inlineDSN bool) (backup string, err error) {
	top, err := readSettings(settingsPath)
	if err != nil {
		return "", err
	}

	hooks, err := readHooks(top["hooks"])
	if err != nil {
		return "", fmt.Errorf("read \"hooks\" in %s: %w; nothing was changed (fix it and re-run)", settingsPath, err)
	}
	// Drop our previous entries across every event, then add the fresh set.
	// Everything else stays as it was written.
	for event, groups := range hooks {
		kept := dropMnemosHooks(groups, bin)
		if len(kept) == 0 && len(groups) > 0 {
			delete(hooks, event)
			continue
		}
		hooks[event] = kept
	}
	for _, spec := range specs {
		group, err := encodeJSON(hookMatcher{
			Matcher: spec.Matcher,
			Hooks: []hookCommand{{
				Type:    "command",
				Command: buildHookCommand(bin, dsn, spec.Sub, inlineDSN),
				Timeout: spec.Timeout,
			}},
		})
		if err != nil {
			return "", err
		}
		hooks[spec.Event] = append(hooks[spec.Event], group)
	}

	encoded, err := encodeJSON(hooks)
	if err != nil {
		return "", err
	}
	top["hooks"] = encoded

	if _, statErr := os.Stat(settingsPath); statErr == nil {
		backup, err = backupOnce(settingsPath)
		if err != nil {
			return "", err
		}
	}
	if err := writeSettings(settingsPath, top); err != nil {
		return backup, err
	}
	return backup, nil
}

// member is one field of a JSON object, kept in the order it was written.
type member struct {
	key   string
	value json.RawMessage
}

// objectMembers splits a JSON object into its fields. ok is false for anything
// that is not one.
func objectMembers(raw json.RawMessage) (members []member, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		t, err := dec.Token()
		key, isKey := t.(string)
		if err != nil || !isKey {
			return nil, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		members = append(members, member{key, value})
	}
	return members, true
}

func joinMembers(members []member) (json.RawMessage, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := encodeJSON(m.key)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// dropMnemosHooks removes our commands from an event's groups. A group without
// any stays byte for byte; one that also holds other hooks loses only ours, and
// keeps its other fields in order; one with only ours goes. A group of a shape
// we do not know is not ours.
func dropMnemosHooks(groups []json.RawMessage, bin string) []json.RawMessage {
	kept := make([]json.RawMessage, 0, len(groups))
	for _, group := range groups {
		if rest, changed := withoutMnemos(group, bin); !changed {
			kept = append(kept, group)
		} else if rest != nil {
			kept = append(kept, rest)
		}
	}
	return kept
}

// withoutMnemos returns the group without our hooks, nil when none is left.
func withoutMnemos(group json.RawMessage, bin string) (rest json.RawMessage, changed bool) {
	members, ok := objectMembers(group)
	if !ok {
		return nil, false
	}
	for i, m := range members {
		if m.key != "hooks" {
			continue
		}
		var all, others []json.RawMessage
		if json.Unmarshal(m.value, &all) != nil {
			return nil, false
		}
		for _, raw := range all {
			var h struct {
				Command string `json:"command"`
				Args    []any  `json:"args"`
			}
			// We never write args, so a hook that has them is not ours.
			if json.Unmarshal(raw, &h) != nil || h.Args != nil || !isMnemosHookCommand(h.Command, bin) {
				others = append(others, raw)
			}
		}
		if len(others) == len(all) {
			return nil, false
		}
		if len(others) == 0 {
			return nil, true
		}
		value, err := encodeJSON(others)
		if err != nil {
			return nil, false
		}
		members[i].value = value
		rest, err = joinMembers(members)
		if err != nil {
			return nil, false
		}
		return rest, true
	}
	return nil, false
}

// readHooks reads the "hooks" setting: an object of events, each a list of
// groups. A missing or null setting is empty; any other shape is an error,
// because writing over it would lose what it says.
func readHooks(raw json.RawMessage) (map[string][]json.RawMessage, error) {
	hooks := map[string][]json.RawMessage{}
	if len(raw) == 0 || string(raw) == "null" {
		return hooks, nil
	}
	if err := json.Unmarshal(raw, &hooks); err != nil {
		return nil, err
	}
	return hooks, nil
}

// encodeJSON is json.Marshal without HTML escaping, so that "&&" in another
// program's command is written back as it was.
func encodeJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// readSettings loads a settings.json into an order-agnostic top-level map,
// returning an empty map when the file is absent.
func readSettings(path string) (map[string]json.RawMessage, error) {
	top := map[string]json.RawMessage{}
	data, err := os.ReadFile(path) //nolint:gosec // operator's settings path
	if err != nil {
		if os.IsNotExist(err) {
			return top, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return top, nil
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("parse %s: %w (fix or move it aside and re-run)", path, err)
	}
	return top, nil
}

// writeSettings writes the top-level map back as pretty JSON, creating parent
// directories as needed.
func writeSettings(path string, top map[string]json.RawMessage) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(top); err != nil {
		return err
	}
	return replaceFile(path, out.Bytes())
}

// replaceFile writes data beside path and renames it over, so that path holds
// either the old content or the new. A link keeps pointing where it did, and an
// existing file keeps its mode.
func replaceFile(path string, data []byte) (err error) {
	mode := os.FileMode(0o600)
	switch target, linkErr := filepath.EvalSymlinks(path); {
	case linkErr == nil:
		info, err := os.Stat(target)
		if err != nil {
			return err
		}
		path, mode = target, info.Mode().Perm()
	case !errors.Is(linkErr, os.ErrNotExist):
		return linkErr
	default:
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%s links to a file that does not exist", path)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// backupOnce keeps the earliest backup: a second run must not write its own
// output over it.
func backupOnce(path string) (string, error) {
	backup := path + ".bak-mnemos"
	switch _, err := os.Stat(backup); {
	case err == nil:
		return backup, nil
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	return backupFile(path)
}

// backupFile copies path to path.bak-mnemos (overwriting a prior backup).
func backupFile(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // operator's settings path
	if err != nil {
		return "", err
	}
	backup := path + ".bak-mnemos"
	if err := os.WriteFile(backup, data, 0o600); err != nil {
		return "", err
	}
	return backup, nil
}

// shQuote single-quotes a string for safe embedding in a POSIX shell command
// string (the form Claude Code executes hook commands as).
func shQuote(s string) string {
	if s == "" {
		return "''"
	}
	// Only quote when necessary to keep common paths readable.
	if !strings.ContainsAny(s, " \t\n'\"\\$`&|;<>()*?[]#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
