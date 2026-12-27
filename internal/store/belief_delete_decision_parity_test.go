package store_test

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	"go.klarlabs.de/bolt"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/store"
)

const (
	namedText = "zebra crossings confuse robots"
	otherText = "quartz clocks drift slowly"
)

// seedNamedBeliefs stores two beliefs, both linked to an entity and both named
// by one decision, and a journal entry about the first.
func seedNamedBeliefs(t *testing.T, conn *store.Conn, backend string) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for id, text := range map[string]string{"cl-named": namedText, "cl-other": otherText} {
		seedClaimWithEntityLink(t, conn, backend, id, "episode of "+id)
		if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: id, Text: text, Type: domain.ClaimTypeFact, Confidence: 0.9, Status: domain.ClaimStatusActive, CreatedAt: at}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Decisions.Append(ctx, domain.Decision{
		ID: "dc-1", Statement: "paint them blue", RiskLevel: domain.RiskLevelLow, Beliefs: []string{"cl-named", "cl-other"}, ChosenAt: at, CreatedAt: at,
	}, domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr-1"}); err != nil {
		t.Fatal(err)
	}
	if conn.Journal != nil {
		if err := conn.Journal.Append(ctx, []domain.JournalEntry{{ID: "j-1", At: at, Kind: domain.JournalKindBeliefTrust, SubjectID: "cl-named", Data: `{"before":1}`}}); err != nil {
			t.Fatal(err)
		}
	}
}

func writerOn(t *testing.T, conn *store.Conn) *govwrite.Writer {
	t.Helper()
	w, err := govwrite.Wrap(conn, bolt.New(bolt.NewJSONHandler(t.Output())))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// The person who deletes a belief is known to the history of the decision that
// loses its link.
func deleter() (context.Context, domain.WrittenBy) {
	by := domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr-2"}
	return attribution.With(context.Background(), by), by
}

func wantLastChange(t *testing.T, conn *store.Conn, versions int, by domain.WrittenBy, beliefs []string) {
	t.Helper()
	got := versionsOf(t, conn, "dc-1")
	if len(got) != versions {
		t.Fatalf("%d versions, want %d: %+v", len(got), versions, got)
	}
	last := got[len(got)-1]
	if last.By != by || last.Change != domain.DecisionRevised || len(last.State.Beliefs) != len(beliefs) ||
		(len(beliefs) > 0 && !reflect.DeepEqual(last.State.Beliefs, beliefs)) || last.State.Statement != "paint them blue" {
		t.Errorf("last change: %+v, want %v by %+v", last, beliefs, by)
	}
}

// A belief that a decision names could not be deleted where foreign keys are
// enforced, and left a link to nothing where they are not (#650).
func TestDeleteBelief_ThatADecisionNames(t *testing.T) {
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			seedNamedBeliefs(t, b.conn, b.name)
			if len(whereStored(t, b.conn, b.name, namedText)) == 0 && b.name != "memory" {
				t.Fatal("the search finds nothing before the deletion either")
			}
			ctx, by := deleter()
			if err := writerOn(t, b.conn).DeleteClaimCascade(ctx, "cl-named"); err != nil {
				t.Fatal(err)
			}
			if rows, err := b.conn.Claims.ListByIDs(ctx, []string{"cl-named", "cl-other"}); err != nil || len(rows) != 1 || rows[0].ID != "cl-other" {
				t.Errorf("beliefs left: %+v, %v; want the other one", rows, err)
			}
			if got, err := b.conn.Decisions.ListBeliefs(ctx, "dc-1"); err != nil || !reflect.DeepEqual(got, []string{"cl-other"}) {
				t.Errorf("the decision rests on %v, %v; want the other belief", got, err)
			}
			wantLastChange(t, b.conn, 2, by, []string{"cl-other"})
			if left := whereStored(t, b.conn, b.name, namedText); len(left) > 0 {
				t.Errorf("the belief's text is still in %v", left)
			}
			// A decision that never named it has nothing to change.
			if err := b.conn.Decisions.UnlinkBelief(ctx, "cl-named", by); err != nil {
				t.Error(err)
			}
			wantLastChange(t, b.conn, 2, by, []string{"cl-other"})
		})
	}
}

func TestReset_WhenADecisionNamesABelief(t *testing.T) {
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			seedNamedBeliefs(t, b.conn, b.name)
			ctx, by := deleter()
			counts, err := writerOn(t, b.conn).Reset(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			if counts.Claims != 2 || counts.Events != 2 {
				t.Errorf("counted %+v, want two beliefs and two episodes", counts)
			}
			wantLastChange(t, b.conn, 2, by, nil)
			for _, text := range []string{namedText, otherText, "episode of"} {
				if left := whereStored(t, b.conn, b.name, text); len(left) > 0 {
					t.Errorf("%q is still in %v", text, left)
				}
			}
		})
	}
}

// Reset used to remove the associations and embeddings and then stop at the
// beliefs. Whatever stops it now, nothing is gone.
func TestReset_RemovesEverythingOrNothing(t *testing.T) {
	for _, b := range openBackends(t) {
		db, ok := b.conn.Raw.(*sql.DB)
		if !ok {
			continue // in memory nothing can stop it half way
		}
		t.Run(b.name, func(t *testing.T) {
			seedNamedBeliefs(t, b.conn, b.name)
			ctx, _ := deleter()
			at := time.Now().UTC()
			if err := b.conn.Relationships.Upsert(ctx, []domain.Relationship{{ID: "rl-1", Type: domain.RelationshipTypeSupports, FromClaimID: "cl-named", ToClaimID: "cl-other", CreatedAt: at}}); err != nil {
				t.Fatal(err)
			}
			if err := b.conn.Embeddings.Upsert(ctx, "cl-named", "claim", []float32{0.1, 0.2}, "m", ""); err != nil {
				t.Fatal(err)
			}
			// Episodes go last. A table that mnemos does not know holds one back.
			column := "TEXT"
			if b.name == "mysql" {
				column = "VARCHAR(190)"
			}
			for _, stmt := range []string{
				"CREATE TABLE holds_back (event_id " + column + " NOT NULL, FOREIGN KEY (event_id) REFERENCES events(id))",
				"INSERT INTO holds_back VALUES ('ev-cl-named')",
			} {
				if _, err := db.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := writerOn(t, b.conn).Reset(ctx, false); err == nil {
				t.Fatal("reset reports success although an episode could not go")
			}
			for table, want := range map[string]int{"claims": 2, "events": 2, "relationships": 1, "embeddings": 1, "claim_evidence": 2, "claim_entities": 2, "decision_beliefs": 2, "decision_versions": 1} {
				if n := countRows(t, db, "SELECT COUNT(*) FROM "+table); n != want {
					t.Errorf("%s: %d row(s) after the failed reset, want %d", table, n, want)
				}
			}
		})
	}
}
