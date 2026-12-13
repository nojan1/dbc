package driver

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/protocol"
)

func init() { Register(postgresDriver{}, "postgresql", "pg") }

type postgresDriver struct{}

func (postgresDriver) Name() string          { return "postgres" }
func (postgresDriver) SQLDriverName() string { return "pgx" }
func (postgresDriver) DefaultPort() int      { return 5432 }

// BuildDSN produces a postgres:// URL. A host starting with "/" is a unix
// socket directory (e.g. /run/postgresql); an empty host lets libpq-style
// defaults apply (PGHOST, then the usual socket directories).
func (postgresDriver) BuildDSN(c *config.Connection, password string) (string, error) {
	u := &url.URL{Scheme: "postgres"}
	q := url.Values{}
	switch {
	case strings.HasPrefix(c.Host, "/"):
		q.Set("host", c.Host)
		if c.Port != 0 {
			q.Set("port", strconv.Itoa(c.Port))
		}
	case c.Port != 0:
		u.Host = c.Host + ":" + strconv.Itoa(c.Port)
	default:
		u.Host = c.Host
	}
	switch {
	case c.User != "" && password != "":
		u.User = url.UserPassword(c.User, password)
	case c.User != "":
		u.User = url.User(c.User)
	case password != "":
		q.Set("password", password)
	}
	if c.Database != "" {
		u.Path = "/" + c.Database
	}
	q.Set("application_name", "dbc")
	for k, v := range c.Params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// noticeSinks routes server notices (RAISE NOTICE, ...) to the Execute call
// currently running on that connection.
var noticeSinks sync.Map // *pgconn.PgConn -> func(*pgconn.Notice)

// OpenDB opens the database with a notice handler installed.
func (postgresDriver) OpenDB(dsn string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	// On cancellation (Ctrl-C) ask the server to cancel the statement, so
	// the session and any open transaction survive. Only if the server does
	// not respond is the connection torn down.
	cfg.BuildContextWatcherHandler = func(pc *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: pc, DeadlineDelay: 10 * time.Second}
	}
	cfg.OnNotice = func(pc *pgconn.PgConn, n *pgconn.Notice) {
		if sink, ok := noticeSinks.Load(pc); ok {
			sink.(func(*pgconn.Notice))(n)
		}
	}
	return stdlib.OpenDB(*cfg), nil
}

// Execute runs SQL with the simple query protocol, which (like psql) allows
// several statements in one call and returns every result.
func (postgresDriver) Execute(ctx context.Context, conn *sql.Conn, query string) (*protocol.Result, error) {
	res := &protocol.Result{Sets: []protocol.ResultSet{}}
	addMsg := func(kind, text string) {
		res.Messages = append(res.Messages, protocol.Message{Kind: kind, Text: text, After: len(res.Sets)})
	}
	err := conn.Raw(func(dc any) error {
		pc := dc.(*stdlib.Conn).Conn()
		pg := pc.PgConn()
		if pg.IsClosed() {
			return sqldriver.ErrBadConn
		}
		noticeSinks.Store(pg, func(n *pgconn.Notice) {
			addMsg("notice", n.Severity+":  "+n.Message)
		})
		defer noticeSinks.Delete(pg)

		types := pc.TypeMap()
		mrr := pg.Exec(ctx, query)
		var stmtErr error
		for mrr.NextResult() {
			rr := mrr.ResultReader()
			fields := rr.FieldDescriptions()
			var rs protocol.ResultSet
			if len(fields) > 0 {
				rs.Columns = make([]protocol.Column, len(fields))
				for i, f := range fields {
					rs.Columns[i] = protocol.Column{Name: f.Name, Type: pgTypeName(types, f.DataTypeOID)}
				}
				rs.Rows = [][]any{}
			}
			for rr.NextRow() {
				vals := rr.Values()
				row := make([]any, len(vals))
				for i, v := range vals {
					row[i] = pgValue(fields[i].DataTypeOID, v)
				}
				rs.Rows = append(rs.Rows, row)
			}
			tag, err := rr.Close()
			if err != nil {
				stmtErr = err
				break
			}
			if rs.Columns != nil {
				res.Sets = append(res.Sets, rs)
			}
			if t := tag.String(); t != "" {
				if tag.Select() {
					addMsg("rows_affected", rowCount(tag.RowsAffected()))
				} else {
					addMsg("rows_affected", t)
				}
			}
		}
		err := mrr.Close()
		if stmtErr != nil {
			err = stmtErr
		}
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			addMsg("error", formatPgError(pgErr, query))
			return nil
		}
		if pgconn.SafeToRetry(err) {
			return sqldriver.ErrBadConn
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func rowCount(n int64) string {
	if n == 1 {
		return "(1 row)"
	}
	return fmt.Sprintf("(%d rows)", n)
}

func pgTypeName(m *pgtype.Map, oid uint32) string {
	if t, ok := m.TypeForOID(oid); ok {
		return t.Name
	}
	return ""
}

// pgValue converts a text-format value. Numbers stay exact (json.Number);
// everything else keeps PostgreSQL's own text representation, as psql shows it.
func pgValue(oid uint32, raw []byte) any {
	if raw == nil {
		return nil
	}
	s := string(raw)
	switch oid {
	case pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID, pgtype.OIDOID, pgtype.XIDOID, pgtype.CIDOID:
		return json.Number(s)
	case pgtype.Float4OID, pgtype.Float8OID, pgtype.NumericOID:
		if json.Valid(raw) {
			return json.Number(s)
		}
		return s // NaN, Infinity
	case pgtype.BoolOID:
		return s == "t"
	}
	return s
}

// formatPgError renders an error the way psql does, including the LINE with a
// caret under the error position.
func formatPgError(e *pgconn.PgError, query string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s:  %s", e.Severity, e.Message)
	if e.Position > 0 {
		if line, col, text, ok := errorLine(query, int(e.Position)); ok {
			prefix := fmt.Sprintf("LINE %d: ", line)
			fmt.Fprintf(&b, "\n%s%s\n%s^", prefix, text, strings.Repeat(" ", utf8.RuneCountInString(prefix)+col))
		}
	}
	if e.Detail != "" {
		b.WriteString("\nDETAIL:  " + e.Detail)
	}
	if e.Hint != "" {
		b.WriteString("\nHINT:  " + e.Hint)
	}
	if e.Where != "" {
		b.WriteString("\nCONTEXT:  " + e.Where)
	}
	return b.String()
}

// errorLine finds the 1-based line of a 1-based character position, the
// 0-based column within it, and the line's text.
func errorLine(query string, pos int) (line, col int, text string, ok bool) {
	runes := []rune(query)
	if pos < 1 || pos > len(runes)+1 {
		return 0, 0, "", false
	}
	line, start := 1, 0
	for i := 0; i < pos-1; i++ {
		if runes[i] == '\n' {
			line++
			start = i + 1
		}
	}
	end := start
	for end < len(runes) && runes[end] != '\n' {
		end++
	}
	return line, pos - 1 - start, strings.ReplaceAll(string(runes[start:end]), "\t", " "), true
}
