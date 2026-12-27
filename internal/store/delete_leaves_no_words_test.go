package store_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// Two words nothing else in these tests contains. The search index stores a word
// without the letters it shares with the one before, so the files are searched
// for the middle of the words.
const (
	beliefWord, beliefPart   = "qxylophonist", "ylophonis"
	episodeWord, episodePart = "jvuvuzelas", "uvuzel"
)

func putEpisode(t *testing.T, conn *store.Conn, id, text string) {
	t.Helper()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if err := conn.Events.Append(context.Background(), domain.Event{ID: id, RunID: "r", SchemaVersion: "1", Content: text, SourceInputID: "in", Timestamp: at, IngestedAt: at, CreatedBy: domain.SystemUser}); err != nil {
		t.Fatal(err)
	}
}

func putBelief(t *testing.T, conn *store.Conn, id, episode, text string, status domain.ClaimStatus) {
	t.Helper()
	ctx := context.Background()
	if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: id, Text: text, Type: domain.ClaimTypeFact, Confidence: 0.8, Status: status, CreatedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: id, EventID: episode}}); err != nil {
		t.Fatal(err)
	}
}

// Deleted means gone from the files too, not only from the tables (#651). The
// text is written, changed and written again among others that make rows and
// index entries move, short and long.
func TestDeleting_LeavesNoWordInTheFiles(t *testing.T) {
	for _, scheme := range []string{"sqlite", "libsql"} {
		for _, repeats := range []int{1, 8, 60, 600} {
			for _, how := range []string{"one by one", "reset"} {
				t.Run(fmt.Sprintf("%s, %d times the word, %s", scheme, repeats, how), func(t *testing.T) {
					ctx, _ := deleter()
					file := filepath.Join(t.TempDir(), "brain.db")
					conn := openAt(t, scheme+"://"+file)
					others := func(prefix string) {
						for i := range 40 {
							ev := fmt.Sprintf("ev-%s-%02d", prefix, i)
							putEpisode(t, conn, ev, strings.Repeat("quiet jumble ", 1+i*7%60))
							putBelief(t, conn, "cl-"+ev, ev, strings.Repeat("quarry jungle ", 1+i*11%60), domain.ClaimStatusActive)
						}
					}
					others("a")
					belief := strings.Repeat(beliefWord+" ", repeats)
					putEpisode(t, conn, "ev-gone", strings.Repeat(episodeWord+" ", repeats))
					for _, status := range []domain.ClaimStatus{domain.ClaimStatusActive, domain.ClaimStatusContested, domain.ClaimStatusActive} {
						putBelief(t, conn, "cl-gone", "ev-gone", "first "+belief, status)
						putBelief(t, conn, "cl-gone", "ev-gone", belief+" second", status)
					}
					if _, err := rawDB(t, conn).ExecContext(ctx, `UPDATE claims SET trust_score = trust_score + 0.01`); err != nil {
						t.Fatal(err)
					}
					others("b")
					for _, part := range []string{beliefPart, episodePart} {
						if inFiles(t, file, part) == 0 {
							t.Fatalf("%q is not found before the deletion either", part)
						}
					}

					w := writerOn(t, conn)
					if how == "reset" {
						if _, err := w.Reset(ctx, false); err != nil {
							t.Fatal(err)
						}
					} else {
						if err := w.DeleteClaimCascade(ctx, "cl-gone"); err != nil {
							t.Fatal(err)
						}
						if n := inFiles(t, file, beliefPart); n != 0 {
							t.Errorf("the belief's word is still in the files %d times", n)
						}
						if _, err := w.DeleteEventCascade(ctx, "ev-gone"); err != nil {
							t.Fatal(err)
						}
					}
					for _, part := range []string{beliefPart, episodePart} {
						if n := inFiles(t, file, part); n != 0 {
							t.Errorf("%q is still in the files %d times", part, n)
						}
					}
				})
			}
		}
	}
}

// A brain from before this has the words in its search index. They go when this
// version first opens it. Free space in the file is left to VACUUM.
func TestOpen_RemovesDeletedWordsFromTheSearchIndex(t *testing.T) {
	ctx := context.Background()
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "old.db")
	conn := openAt(t, dsn)
	db := rawDB(t, conn)
	for _, stmt := range []string{
		`INSERT INTO claims_fts(claims_fts, rank) VALUES('secure-delete', 0)`,
		`INSERT INTO events_fts(events_fts, rank) VALUES('secure-delete', 0)`,
		`PRAGMA user_version = 43`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	putEpisode(t, conn, "ev-stays", "a quiet street")
	putBelief(t, conn, "cl-stays", "ev-stays", "the street is quiet", domain.ClaimStatusActive)
	putEpisode(t, conn, "ev-gone", episodeWord)
	putBelief(t, conn, "cl-gone", "ev-gone", beliefWord, domain.ClaimStatusActive)
	if _, err := writerOn(t, conn).DeleteEventCascade(ctx, "ev-gone"); err != nil {
		t.Fatal(err)
	}
	inIndex := func(part string) int {
		return countRows(t, rawDB(t, conn), `SELECT (SELECT COUNT(*) FROM claims_fts_data WHERE instr(block, CAST(? AS BLOB))) + (SELECT COUNT(*) FROM events_fts_data WHERE instr(block, CAST(? AS BLOB)))`, part, part)
	}
	if inIndex(beliefPart) == 0 || inIndex(episodePart) == 0 {
		t.Fatal("the old way leaves no words, so nothing is tested")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	conn = openAt(t, dsn)
	for _, part := range []string{beliefPart, episodePart} {
		if n := inIndex(part); n != 0 {
			t.Errorf("%q is still in %d blocks of the search index", part, n)
		}
	}
	if hits := countRows(t, rawDB(t, conn), `SELECT COUNT(*) FROM claims_fts WHERE claims_fts MATCH 'street'`); hits != 1 {
		t.Errorf("the belief that stays is found %d times, want once", hits)
	}
}
