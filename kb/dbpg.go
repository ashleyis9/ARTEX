package knowledge

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"unicode"
)

// DB is a thin wrapper over *sql.DB that rebinds SQLite-style "?" placeholders
// to PostgreSQL "$n" placeholders before delegating. The kb package was ported
// from Tigga (SQLite); keeping the "?" call sites unchanged keeps the port diff
// small while running on artex's PostgreSQL.
type DB struct {
	*sql.DB
}

// NewDB wraps an existing *sql.DB (artex db.DB embeds *sql.DB, so pass d.DB).
func NewDB(db *sql.DB) *DB { return &DB{DB: db} }

func (d *DB) Query(query string, args ...any) (*sql.Rows, error) {
	if d == nil || d.DB == nil {
		return nil, sql.ErrConnDone
	}
	return d.DB.Query(rebind(query), args...)
}

func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if d == nil || d.DB == nil {
		return nil, sql.ErrConnDone
	}
	return d.DB.QueryContext(ctx, rebind(query), args...)
}

func (d *DB) QueryRow(query string, args ...any) *sql.Row {
	return d.DB.QueryRow(rebind(query), args...)
}

func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.DB.QueryRowContext(ctx, rebind(query), args...)
}

func (d *DB) Exec(query string, args ...any) (sql.Result, error) {
	if d == nil || d.DB == nil {
		return nil, sql.ErrConnDone
	}
	return d.DB.Exec(rebind(query), args...)
}

func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if d == nil || d.DB == nil {
		return nil, sql.ErrConnDone
	}
	return d.DB.ExecContext(ctx, rebind(query), args...)
}

// rebind replaces each "?" outside single/double-quoted literals with "$1", "$2", ...
func rebind(query string) string {
	query = pgFriendly(query)
	if !strings.ContainsRune(query, '?') {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	n := 0
	var quote byte
	for i := 0; i < len(query); i++ {
		c := query[i]
		if quote != 0 {
			b.WriteByte(c)
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			b.WriteByte(c)
		case '?':
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// pgFriendly converts a handful of SQLite-only constructs used by the ported
// kb SQL into PostgreSQL equivalents.
func pgFriendly(query string) string {
	q := strings.TrimSpace(query)
	_ = unicode.IsSpace
	// datetime('now') -> NOW()
	q = strings.ReplaceAll(q, "datetime('now')", "NOW()")
	return q
}

// Tx wraps *sql.Tx with the same "?" -> "$n" rebinding.
type Tx struct{ *sql.Tx }

func (d *DB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*Tx, error) {
	tx, err := d.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Tx{Tx: tx}, nil
}

func (t *Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return t.Tx.ExecContext(ctx, rebind(query), args...)
}

func (t *Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return t.Tx.QueryContext(ctx, rebind(query), args...)
}

func (t *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.Tx.QueryRowContext(ctx, rebind(query), args...)
}
