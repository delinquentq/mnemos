package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
)

// Somebody who keeps reading prevents the log from being emptied. A deletion
// does not wait for that: it would wait for every belief again, and hold up
// every other writer meanwhile. The log is emptied when the reader is done, at
// the latest when the brain is closed.
func TestDelete_DoesNotWaitForAReader(t *testing.T) {
	ctx, _ := deleter()
	file := filepath.Join(t.TempDir(), "brain.db")
	conn := openAt(t, "sqlite://"+file)
	putEpisode(t, conn, "ev-gone", episodeWord)
	for i := range 6 {
		putBelief(t, conn, fmt.Sprintf("cl-%d", i), "ev-gone", fmt.Sprintf("%s number %d", beliefWord, i), domain.ClaimStatusActive)
	}
	reader := rawDB(t, openAt(t, "sqlite://"+file))
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM claims`).Scan(&n); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if _, err := writerOn(t, conn).DeleteEventCascade(ctx, "ev-gone"); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("deleting an episode with 6 beliefs while somebody reads: %v", took)
	if took > 2*time.Second {
		t.Errorf("the deletion waited %v for the reader", took)
	}
	if inFiles(t, file, beliefPart) == 0 {
		t.Fatal("the log is empty although somebody reads: nothing is tested")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil { // the reader's program goes on
		t.Fatal(err)
	}
	for _, part := range []string{beliefPart, episodePart} {
		if n := inFiles(t, file, part); n != 0 {
			t.Errorf("%q is still in the files %d times after closing", part, n)
		}
	}
}

// RefutedBeliefs is a part of Beliefs, so a deleted belief leaves both. The
// history keeps that it was refuted.
func TestDeleteBelief_ThatADecisionLearnedWasWrong(t *testing.T) {
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			seedNamedBeliefs(t, b.conn, b.name)
			ctx, by := deleter()
			d, err := b.conn.Decisions.GetByID(ctx, "dc-1")
			if err != nil {
				t.Fatal(err)
			}
			d.RefutedBeliefs, d.FailedOutcomeID = []string{"cl-named", "cl-other"}, "oc-1"
			if err := b.conn.Decisions.Append(ctx, d, by); err != nil {
				t.Fatal(err)
			}
			if err := writerOn(t, b.conn).DeleteClaimCascade(ctx, "cl-named"); err != nil {
				t.Fatal(err)
			}
			got, err := b.conn.Decisions.GetByID(ctx, "dc-1")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.RefutedBeliefs, []string{"cl-other"}) || got.FailedOutcomeID != "oc-1" {
				t.Errorf("refuted %v by %q, want the belief that stays, by oc-1", got.RefutedBeliefs, got.FailedOutcomeID)
			}
			versions := versionsOf(t, b.conn, "dc-1")
			if before := versions[len(versions)-2].State.RefutedBeliefs; len(before) != 2 {
				t.Errorf("the history has %v as refuted before, want both", before)
			}
		})
	}
}

// The link goes before the belief. When the belief then cannot go, a second run
// finishes it, and the decision is not changed twice.
func TestDeleteBelief_ASecondRunFinishesIt(t *testing.T) {
	for _, b := range openBackends(t) {
		db, ok := b.conn.Raw.(*sql.DB)
		if !ok {
			continue // in memory the last step cannot fail
		}
		t.Run(b.name, func(t *testing.T) {
			seedNamedBeliefs(t, b.conn, b.name)
			ctx, by := deleter()
			column := "TEXT"
			if b.name == "mysql" {
				column = "VARCHAR(190)"
			}
			for _, stmt := range []string{
				"CREATE TABLE holds_back (claim_id " + column + " NOT NULL, FOREIGN KEY (claim_id) REFERENCES claims(id))",
				"INSERT INTO holds_back VALUES ('cl-named')",
			} {
				if _, err := db.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			w := writerOn(t, b.conn)
			var partial *govwrite.PartialDeleteError
			if err := w.DeleteClaimCascade(ctx, "cl-named"); !errors.As(err, &partial) || !partial.Tombstoned {
				t.Fatalf("got %v, want a deletion that stopped half way", err)
			}
			if rows, err := b.conn.Claims.ListByIDs(ctx, []string{"cl-named"}); err != nil || len(rows) != 1 || rows[0].Status != domain.ClaimStatusDeprecated {
				t.Errorf("after the first run: %+v, %v; want the belief, deprecated", rows, err)
			}
			if _, err := db.ExecContext(ctx, "DROP TABLE holds_back"); err != nil {
				t.Fatal(err)
			}
			if err := w.DeleteClaimCascade(ctx, "cl-named"); err != nil {
				t.Fatalf("the second run: %v", err)
			}
			if rows, err := b.conn.Claims.ListByIDs(ctx, []string{"cl-named"}); err != nil || len(rows) != 0 {
				t.Errorf("after the second run: %+v, %v", rows, err)
			}
			wantLastChange(t, b.conn, 2, by, []string{"cl-other"})
			if left := whereStored(t, b.conn, b.name, namedText); len(left) > 0 {
				t.Errorf("the belief's text is still in %v", left)
			}
		})
	}
}

// A brain can hold more decisions than a statement may have values: 32,766 on
// SQLite, 65,535 on Postgres and MySQL.
func TestReadingManyDecisions_StaysBelowTheLimitOfValues(t *testing.T) {
	const many = 70_000
	ctx := context.Background()
	decisions := make([]domain.Decision, many)
	for i := range decisions {
		decisions[i] = domain.Decision{ID: fmt.Sprintf("dc-%d", i), Statement: "s", RiskLevel: domain.RiskLevelLow}
	}
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			if got, err := decisionread.Read(ctx, b.conn, decisions, time.Now(), nil); err != nil || len(got) != many {
				t.Errorf("read %d, %v", len(got), err)
			}
		})
	}
}
