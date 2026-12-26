package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"go.klarlabs.de/mnemos/internal/store"
)

// auditExport is the on-the-wire shape of `mnemos audit`. Top-level fields
// are explicitly listed so a downstream compliance tool can validate the
// document against a schema. The schema_version lets future changes break
// backwards compatibility deliberately rather than silently.
type auditExport struct {
	SchemaVersion string              `json:"schema_version"`
	GeneratedAt   string              `json:"generated_at"`
	DBPath        string              `json:"db_path"`
	Counts        auditCounts         `json:"counts"`
	Events        []eventDTO          `json:"episodes"`
	Claims        []claimDTO          `json:"beliefs"`
	Evidence      []claimEvidenceItem `json:"evidence"`
	Relationships []relationshipDTO   `json:"associations"`
	Embeddings    []embeddingDTO      `json:"embeddings,omitempty"`
	Decisions     []auditDecisionDTO  `json:"decisions"`
	Actions       []actionDTO         `json:"actions"`
	Outcomes      []outcomeDTO        `json:"outcomes"`
	Expectations  []expectationDTO    `json:"expectations"`
	// ReferencesLeftOut is set when --no-references kept the links of the
	// decisions out of this file.
	ReferencesLeftOut bool `json:"references_left_out,omitempty"`
	// LeftOut names what the brain stores and no export holds.
	LeftOut []auditLeftOutDTO `json:"left_out"`
}

// auditOptions says what the export holds.
type auditOptions struct{ embeddings, references bool }

type auditCounts struct {
	Events        int `json:"episodes"`
	Claims        int `json:"beliefs"`
	Evidence      int `json:"evidence"`
	Relationships int `json:"associations"`
	Embeddings    int `json:"embeddings"`
	Decisions     int `json:"decisions"`
	Actions       int `json:"actions"`
	Outcomes      int `json:"outcomes"`
	Expectations  int `json:"expectations"`
}

// auditSchemaVersion: v2 was the ADR-0011 rename to episodes, beliefs and
// associations. v3 (#637) adds decisions, actions, outcomes, expectations and
// left_out, and changes nothing that v2 had.
const auditSchemaVersion = "audit.v3"

// handleAudit dispatches `mnemos audit` and its subcommands.
//
// `mnemos audit` (no subcommand) is a point-in-time snapshot for reviews. It
// is no backup: nothing reads it back in. `mnemos audit who
// <id>` filters to a single principal's writes — the F.5 audit
// surface that closes the loop on per-actor governance.
func handleAudit(args []string, flags Flags) {
	if len(args) > 0 && args[0] == "who" {
		handleAuditWho(args[1:], flags)
		return
	}

	opts := auditOptions{references: true}
	for _, a := range args {
		switch a {
		case "--include-embeddings":
			opts.embeddings = true
		case "--no-references":
			opts.references = false
		default:
			exitWithMnemosError(false, NewUserError("unknown audit flag %q", a))
			return
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open database"))
		return
	}
	defer closeConn(conn)

	// Redacted: the export is written to a file and archived, so it must not
	// carry the DSN's password (see displayDSN).
	export, err := buildAuditExport(ctx, conn, displayDSN(), opts)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "build audit export"))
		return
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(export); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "encode audit export"))
		return
	}
	fmt.Fprintln(os.Stderr, "note: not a backup; to keep everything, copy the database. Not in this export: "+auditLeftOutSummary())
}

// warnDecisionsLeftOut says how many decisions the brain holds that where does
// not contain, and says nothing when there are none.
func warnDecisionsLeftOut(ctx context.Context, conn *store.Conn, w io.Writer, where string) error {
	if conn.Decisions == nil {
		return nil
	}
	n, err := conn.Decisions.CountAll(ctx)
	if err != nil || n == 0 {
		return err
	}
	_, err = fmt.Fprintf(w, "note: %d decision(s) and their history are not part of %s; a copy of the database keeps them\n", n, where)
	return err
}

func buildAuditExport(ctx context.Context, conn *store.Conn, dbPath string, opts auditOptions) (auditExport, error) {
	events, err := loadAllEventsForPush(ctx, conn)
	if err != nil {
		return auditExport{}, fmt.Errorf("load events: %w", err)
	}
	claims, evidence, err := loadAllClaimsForPush(ctx, conn)
	if err != nil {
		return auditExport{}, fmt.Errorf("load claims: %w", err)
	}
	rels, err := loadAllRelationshipsForPush(ctx, conn)
	if err != nil {
		return auditExport{}, fmt.Errorf("load relationships: %w", err)
	}

	decisions, err := loadDecisionsForAudit(ctx, conn, opts.references)
	if err != nil {
		return auditExport{}, fmt.Errorf("load decisions: %w", err)
	}
	actions, err := loadActionsForAudit(ctx, conn)
	if err != nil {
		return auditExport{}, fmt.Errorf("load actions: %w", err)
	}
	outcomes, err := loadOutcomesForAudit(ctx, conn)
	if err != nil {
		return auditExport{}, fmt.Errorf("load outcomes: %w", err)
	}
	expectations, err := loadExpectationsForAudit(ctx, conn, claims)
	if err != nil {
		return auditExport{}, fmt.Errorf("load expectations: %w", err)
	}

	export := auditExport{
		SchemaVersion: auditSchemaVersion,
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		DBPath:        dbPath,
		Events:        events,
		Claims:        claims,
		Evidence:      evidence,
		Relationships: rels,
		Decisions:     decisions,
		Actions:       actions,
		Outcomes:      outcomes,
		Expectations:  expectations,

		ReferencesLeftOut: !opts.references,
		LeftOut:           auditLeftOut,
		Counts: auditCounts{
			Events:        len(events),
			Claims:        len(claims),
			Evidence:      len(evidence),
			Relationships: len(rels),
			Decisions:     len(decisions),
			Actions:       len(actions),
			Outcomes:      len(outcomes),
			Expectations:  len(expectations),
		},
	}

	if opts.embeddings {
		embs, err := loadAllEmbeddingsForPush(ctx, conn)
		if err != nil {
			return auditExport{}, fmt.Errorf("load embeddings: %w", err)
		}
		export.Embeddings = embs
		export.Counts.Embeddings = len(embs)
	}

	return export, nil
}
