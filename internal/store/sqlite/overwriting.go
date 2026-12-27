package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
)

// overwritingConn is a connection on which SQLite overwrites what it deletes or
// moves with zeros (PRAGMA secure_delete). By default it only marks the space as
// free, and the bytes stay in the file.
//
// Every transaction that writes a decision's text needs it, not only the one that
// deletes it: recording a decision again and moving rows between pages leave
// copies too, and no later deletion can find those.
type overwritingConn struct {
	*sql.Conn
	before int // the setting to put back, -1 when there is none
}

// overwriting returns a connection of its own from the pool. A database that
// does not know the setting, such as a remote libSQL server, is written to
// without it.
func (r DecisionRepository) overwriting(ctx context.Context) (overwritingConn, error) {
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return overwritingConn{}, fmt.Errorf("open connection: %w", err)
	}
	c := overwritingConn{Conn: conn, before: -1}
	if before, err := pragma(ctx, conn, "PRAGMA secure_delete"); err == nil {
		if _, err := pragma(ctx, conn, "PRAGMA secure_delete = ON"); err == nil {
			c.before = before
		}
	}
	return c, nil
}

// release puts the setting back and returns the connection to the pool.
func (c overwritingConn) release() {
	if c.before >= 0 {
		_, _ = pragma(context.Background(), c.Conn, fmt.Sprintf("PRAGMA secure_delete = %d", c.before))
	}
	_ = c.Close()
}

// emptyLog moves the write-ahead log into the database file and empties it: it
// holds the pages as they were before. That fails while somebody else reads.
func (c overwritingConn) emptyLog(ctx context.Context) domain.DeletedText {
	if c.before < 0 {
		return domain.DeletedTextUntilCleanup
	}
	if busy, err := pragma(ctx, c.Conn, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil || busy != 0 {
		return domain.DeletedTextInLog
	}
	return domain.DeletedTextGone
}

// pragma runs one and returns the first number it answers with.
func pragma(ctx context.Context, conn *sql.Conn, statement string) (int, error) {
	rows, err := conn.QueryContext(ctx, statement)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return 0, errors.Join(rows.Err(), errors.New("no answer to "+statement))
	}
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	first, rest := 0, make([]any, len(columns))
	for i := range rest {
		rest[i] = new(any)
	}
	rest[0] = &first
	if err := rows.Scan(rest...); err != nil {
		return 0, err
	}
	return first, rows.Err()
}

// logsToEmpty holds the databases whose log still has pages from before a
// deletion, because somebody was reading. See emptyLog and Close.
var logsToEmpty sync.Map // *sql.DB -> struct{}

// waitOnClose is how long Close waits for a reader. SQLite holds up other
// writers meanwhile.
const waitOnClose = time.Second

// emptyLog moves the write-ahead log into the database file and empties it,
// after a deletion on db's own connections: the log holds the pages as they were
// before. It runs after every deleted row, so it does not wait for somebody who
// reads. The next deletion tries again, and so does Close.
func emptyLog(ctx context.Context, db *sql.DB) {
	if emptied := tryEmptyLog(ctx, db, 0); emptied {
		logsToEmpty.Delete(db)
		return
	}
	if _, known := logsToEmpty.LoadOrStore(db, struct{}{}); !known {
		slog.Warn("another program is reading the brain, so deleted text is still in the database log; the next deletion or closing the brain removes it")
	}
}

// Close closes db. When a deletion could not empty the log, it tries once more
// and waits a moment for whoever is reading.
func Close(db *sql.DB) error {
	if _, left := logsToEmpty.LoadAndDelete(db); left && !tryEmptyLog(context.Background(), db, waitOnClose) {
		slog.Warn("another program is still reading the brain, so deleted text stays in the database log until the last program closes it")
	}
	return db.Close()
}

// tryEmptyLog reports false when the log still holds what was deleted.
func tryEmptyLog(ctx context.Context, db *sql.DB, wait time.Duration) bool {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	if on, err := pragma(ctx, conn, "PRAGMA secure_delete"); err != nil || on != 1 {
		return true // a server that does not know the setting keeps its own log
	}
	before, err := pragma(ctx, conn, "PRAGMA busy_timeout")
	if err != nil {
		return false
	}
	defer func() {
		_, _ = pragma(context.Background(), conn, fmt.Sprintf("PRAGMA busy_timeout = %d", before))
	}()
	if _, err := pragma(ctx, conn, fmt.Sprintf("PRAGMA busy_timeout = %d", wait.Milliseconds())); err != nil {
		return false
	}
	busy, err := pragma(ctx, conn, "PRAGMA wal_checkpoint(TRUNCATE)")
	return err == nil && busy == 0
}
