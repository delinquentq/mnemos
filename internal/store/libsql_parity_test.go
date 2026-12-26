package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

func openAt(t *testing.T, dsn string) *store.Conn {
	t.Helper()
	conn, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open %s: %v", dsn, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func rawDB(t *testing.T, conn *store.Conn) *sql.DB {
	t.Helper()
	db, ok := conn.Raw.(*sql.DB)
	if !ok {
		t.Fatalf("raw handle is %T, want *sql.DB", conn.Raw)
	}
	return db
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// libSQL uses SQLite's schema and SQLite's repositories. A store that SQLite
// has and libSQL does not is a line somebody forgot, not a limit of libSQL
// (#645).
func TestLibSQL_OffersEveryStoreSQLiteDoes(t *testing.T) {
	sqlite := reflect.ValueOf(*openAt(t, "sqlite://"+filepath.Join(t.TempDir(), "a.db")))
	libsql := reflect.ValueOf(*openAt(t, "libsql://"+filepath.Join(t.TempDir(), "b.db")))
	for i := range sqlite.NumField() {
		field := sqlite.Type().Field(i)
		if field.Type.Kind() != reflect.Interface || sqlite.Field(i).IsNil() {
			continue
		}
		if libsql.Field(i).IsNil() {
			t.Errorf("libSQL offers no %s, and SQLite does", field.Name)
		}
	}
}

// Without foreign keys a constraint that is declared does nothing, on whichever
// connection of the pool a statement lands.
func TestLibSQL_LocalFileEnforcesForeignKeysOnEveryConnection(t *testing.T) {
	db := rawDB(t, openAt(t, "libsql://"+filepath.Join(t.TempDir(), "fk.db")))
	ctx := context.Background()
	for i := range 3 {
		c, err := db.Conn(ctx) // held until the end, so each one is another connection
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		var on int
		if err := c.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&on); err != nil {
			t.Fatal(err)
		}
		if on != 1 {
			t.Errorf("connection %d: foreign_keys = %d, want 1", i, on)
		}
	}
}

// Whoever deletes a belief because of what it says expects its words to be gone
// (#647). On a libSQL server mnemos cannot rely on foreign keys, so the deletes
// have to name every table themselves: that is the third case.
func TestDeletingBeliefs_LeavesNoRowThatRefersToThem(t *testing.T) {
	for _, name := range []string{"sqlite", "libsql", "libsql without foreign keys"} {
		t.Run(name, func(t *testing.T) {
			scheme, _, noFK := strings.Cut(name, " ")
			ctx := context.Background()
			conn := openAt(t, scheme+"://"+filepath.Join(t.TempDir(), "b.db"))
			db := rawDB(t, conn)
			if noFK {
				db.SetMaxOpenConns(1)
				if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
					t.Fatal(err)
				}
			}
			for id, text := range map[string]string{"c-1": "zebra crossings confuse robots", "c-2": "quartz clocks drift slowly", "c-3": "copper pipes burst overnight"} {
				seedClaimWithEntityLink(t, conn, scheme, id, text)
				if err := conn.Expectations.Upsert(ctx, domain.Expectation{ClaimID: id, Predicted: 1, Horizon: time.Now().Add(time.Hour), CreatedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
				if err := conn.Entities.UnlinkClaim(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			if n := countRows(t, db, `SELECT COUNT(*) FROM claim_tokens WHERE claim_id = 'c-1'`); n == 0 {
				t.Fatal("no words stored: the test would pass without testing anything")
			}
			check := func(after, where string) {
				t.Helper()
				if n := countRows(t, db, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
					t.Errorf("after %s: %d row(s) refer to something deleted", after, n)
				}
				for _, table := range []string{"claim_tokens", "claim_expectations", "claim_evidence", "claims_fts_map"} {
					if n := countRows(t, db, `SELECT COUNT(*) FROM `+table+where); n != 0 {
						t.Errorf("after %s: %d row(s) left in %s", after, n, table)
					}
				}
			}
			if err := conn.Claims.DeleteCascade(ctx, "c-1"); err != nil {
				t.Fatal(err)
			}
			check("deleting one", ` WHERE claim_id = 'c-1'`)
			if n := countRows(t, db, `SELECT COUNT(*) FROM claim_tokens WHERE claim_id = 'c-2'`); n == 0 {
				t.Error("deleting one belief removed another one's words")
			}
			if err := conn.Claims.DeleteAll(ctx); err != nil {
				t.Fatal(err)
			}
			check("deleting all", ``)
		})
	}
}

// What earlier versions left behind goes when this one first opens the brain.
func TestOpen_RemovesWordsOfBeliefsThatNoLongerExist(t *testing.T) {
	ctx := context.Background()
	dsn := "libsql://" + filepath.Join(t.TempDir(), "old.db")
	conn := openAt(t, dsn)
	seedClaimWithEntityLink(t, conn, "libsql", "c-stays", "quartz clocks drift slowly")
	db := rawDB(t, conn)
	kept := countRows(t, db, `SELECT COUNT(*) FROM claim_tokens`)
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`PRAGMA foreign_keys = OFF`, `PRAGMA user_version = 43`, `INSERT INTO claim_tokens(token, claim_id) VALUES ('zebra', 'c-gone'), ('robots', 'c-gone')`} {
		if _, err := c.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	_ = c.Close()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	db = rawDB(t, openAt(t, dsn))
	if n := countRows(t, db, `SELECT COUNT(*) FROM claim_tokens WHERE claim_id = 'c-gone'`); n != 0 {
		t.Errorf("%d word(s) of a deleted belief are still there after opening", n)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM claim_tokens`); n != kept {
		t.Errorf("%d words are left, want the %d of the belief that stays", n, kept)
	}
}
