package driver

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/golang-sql/sqlexp"
	mssql "github.com/microsoft/go-mssqldb"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/protocol"
)

func init() { Register(mssqlDriver{}) }

type mssqlDriver struct{}

func (mssqlDriver) Name() string          { return "mssql" }
func (mssqlDriver) SQLDriverName() string { return "sqlserver" }
func (mssqlDriver) DefaultPort() int      { return 1433 }

// BuildDSN produces a sqlserver:// URL. A host of the form `server\instance`
// selects a named instance.
func (d mssqlDriver) BuildDSN(c *config.Connection, password string) (string, error) {
	if c.Host == "" {
		return "", fmt.Errorf("mssql: host is required")
	}
	host, instance, _ := strings.Cut(c.Host, `\`)
	u := &url.URL{Scheme: "sqlserver", Host: host}
	if c.Port != 0 {
		u.Host = host + ":" + strconv.Itoa(c.Port)
	}
	if instance != "" {
		u.Path = "/" + instance
	}
	if c.User != "" {
		u.User = url.UserPassword(c.User, password)
	}
	q := url.Values{}
	if c.Database != "" {
		q.Set("database", c.Database)
	}
	q.Set("app name", "dbc")
	for k, v := range c.Params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Execute runs T-SQL, splitting it into batches on sqlcmd-style "GO" lines.
func (d mssqlDriver) Execute(ctx context.Context, conn *sql.Conn, query string) (*protocol.Result, error) {
	res := &protocol.Result{Sets: []protocol.ResultSet{}}
	for i, b := range splitBatches(query) {
		for n := 0; n < b.count; n++ {
			err := executeBatch(ctx, conn, b.sql, res)
			if err == nil {
				continue
			}
			// An error before anything ran is returned as-is so the caller
			// may reconnect and retry. Later on, retrying would re-run
			// batches that already executed, so report and stop instead.
			if (i == 0 && n == 0) || ctx.Err() != nil {
				return nil, err
			}
			res.Messages = append(res.Messages, protocol.Message{Kind: "error", Text: mssqlError(err), After: len(res.Sets)})
			return res, nil
		}
	}
	return res, nil
}

type batch struct {
	sql   string
	count int
}

var goLine = regexp.MustCompile(`(?i)^\s*GO(?:\s+(\d+))?\s*(?:--.*)?$`)

// splitBatches splits a script on lines consisting of "GO" (optionally
// "GO n" to repeat the batch n times). Like sqlcmd it is line based, so a GO
// line inside a multi-line string or comment also splits.
func splitBatches(script string) []batch {
	var out []batch
	var cur []string
	flush := func(count int) {
		text := strings.Join(cur, "\n")
		cur = cur[:0]
		if strings.TrimSpace(text) != "" && count > 0 {
			out = append(out, batch{sql: text, count: count})
		}
	}
	for _, line := range strings.Split(script, "\n") {
		if m := goLine.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			count := 1
			if m[1] != "" {
				count, _ = strconv.Atoi(m[1])
			}
			flush(count)
			continue
		}
		cur = append(cur, line)
	}
	flush(1)
	return out
}

// executeBatch runs one T-SQL batch using the driver's message queue, which
// yields every result set, PRINT/RAISERROR output and row counts in order,
// the same way sqlcmd does.
func executeBatch(ctx context.Context, conn *sql.Conn, query string, res *protocol.Result) error {
	addMsg := func(kind, text string) {
		res.Messages = append(res.Messages, protocol.Message{Kind: kind, Text: text, After: len(res.Sets)})
	}

	retmsg := &sqlexp.ReturnMessage{}
	rows, err := conn.QueryContext(ctx, query, retmsg)
	if err != nil {
		return err
	}
	defer rows.Close()

	lastErr := ""
	for active := true; active; {
		switch m := retmsg.Message(ctx).(type) {
		case sqlexp.MsgNotice:
			addMsg("notice", m.Message.String())
		case sqlexp.MsgError:
			lastErr = m.Error.Error()
			addMsg("error", mssqlError(m.Error))
		case sqlexp.MsgRowsAffected:
			addMsg("rows_affected", rowsAffected(m.Count))
		case sqlexp.MsgNext:
			rs, err := ScanResultSet(rows, mssqlValue)
			if rs.Columns != nil {
				res.Sets = append(res.Sets, rs)
			}
			if err != nil && err.Error() != lastErr {
				lastErr = err.Error()
				addMsg("error", mssqlError(err))
			}
		case sqlexp.MsgNextResultSet:
			active = rows.NextResultSet()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil && err.Error() != lastErr {
		addMsg("error", mssqlError(err))
	}
	return nil
}

// mssqlError formats server errors the way sqlcmd does.
func mssqlError(err error) string {
	var e mssql.Error
	if !errors.As(err, &e) {
		return err.Error()
	}
	head := fmt.Sprintf("Msg %d, Level %d, State %d", e.Number, e.Class, e.State)
	if e.ProcName != "" {
		head += ", Procedure " + e.ProcName
	}
	return fmt.Sprintf("%s, Line %d\n%s", head, e.LineNo, e.Message)
}

func rowsAffected(n int64) string {
	if n == 1 {
		return "(1 row affected)"
	}
	return fmt.Sprintf("(%d rows affected)", n)
}

func mssqlValue(dbType string, v any) any {
	if v == nil {
		return nil
	}
	switch dbType {
	case "DECIMAL", "MONEY", "SMALLMONEY":
		if b, ok := v.([]byte); ok {
			return json.Number(b)
		}
	case "UNIQUEIDENTIFIER":
		var u mssql.UniqueIdentifier
		if err := u.Scan(v); err == nil {
			return u.String()
		}
	case "BINARY", "VARBINARY", "IMAGE", "TIMESTAMP", "ROWVERSION":
		if b, ok := v.([]byte); ok {
			return "0x" + strings.ToUpper(hex.EncodeToString(b))
		}
	}
	if t, ok := v.(time.Time); ok {
		switch dbType {
		case "DATE":
			return t.Format("2006-01-02")
		case "TIME":
			return t.Format("15:04:05.9999999")
		case "DATETIMEOFFSET":
			return t.Format("2006-01-02 15:04:05.9999999 -07:00")
		default:
			return t.Format("2006-01-02 15:04:05.9999999")
		}
	}
	return GenericValue(dbType, v)
}
