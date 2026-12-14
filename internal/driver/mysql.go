package driver

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

func init() { Register(mysqlDriver{}, "mariadb") }

type mysqlDriver struct{}

func (mysqlDriver) Name() string          { return "mysql" }
func (mysqlDriver) SQLDriverName() string { return "mysql" }
func (mysqlDriver) DefaultPort() int      { return 3306 }

// BuildDSN produces a go-sql-driver DSN. A host starting with "/" is the
// path of a unix socket (e.g. /run/mysqld/mysqld.sock). Params may be driver
// options (tls=true) or session variables (sql_mode='ANSI').
func (d mysqlDriver) BuildDSN(c *config.Connection, password string) (string, error) {
	cfg := mysql.NewConfig()
	cfg.User = c.User
	cfg.Passwd = password
	cfg.DBName = c.Database
	cfg.ConnectionAttributes = "program_name:dbc"
	switch {
	case strings.HasPrefix(c.Host, "/"):
		cfg.Net, cfg.Addr = "unix", c.Host
	default:
		host := c.Host
		if host == "" {
			host = "localhost"
		}
		port := c.Port
		if port == 0 {
			port = d.DefaultPort()
		}
		cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(host, strconv.Itoa(port))
	}
	dsn := cfg.FormatDSN()
	if len(c.Params) > 0 {
		keys := make([]string, 0, len(c.Params))
		for k := range c.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		for _, k := range keys {
			dsn += sep + url.QueryEscape(k) + "=" + url.QueryEscape(c.Params[k])
			sep = "&"
		}
	}
	if _, err := mysql.ParseDSN(dsn); err != nil {
		return "", fmt.Errorf("mysql: %w", err)
	}
	return dsn, nil
}

// mysqlConns remembers the server thread id of each open driver connection
// and how to open a side connection, so a running statement can be stopped
// with KILL QUERY instead of dropping the session.
var mysqlConns sync.Map // sqldriver.Conn -> *mysqlConnInfo

type mysqlConnInfo struct {
	id        int64
	connector sqldriver.Connector
}

type mysqlConnector struct{ sqldriver.Connector }

func (c mysqlConnector) Connect(ctx context.Context) (sqldriver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	info := &mysqlConnInfo{connector: c.Connector}
	if q, ok := conn.(sqldriver.QueryerContext); ok {
		if rows, err := q.QueryContext(ctx, "SELECT CONNECTION_ID()", nil); err == nil {
			v := make([]sqldriver.Value, 1)
			if rows.Next(v) == nil {
				info.id, _ = v[0].(int64)
			}
			rows.Close()
		}
	}
	mysqlConns.Store(conn, info)
	return conn, nil
}

func (mysqlDriver) OpenDB(dsn string) (*sql.DB, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(mysqlConnector{conn}), nil
}

func (d mysqlDriver) Dialect() sqlcomplete.Dialect { return mysqlDialect }

// Execute splits the script into statements like the mysql client does
// (honouring DELIMITER) and runs them one by one, stopping at the first error.
func (d mysqlDriver) Execute(ctx context.Context, conn *sql.Conn, query string) (*protocol.Result, error) {
	res := &protocol.Result{Sets: []protocol.ResultSet{}}
	stmts, rest, _ := mysqlDialect.Split(query, ";")
	if rest != "" {
		stmts = append(stmts, rest)
	}

	// Statements run on a context that is not cancelled with ctx: the driver
	// would close the connection. Instead, cancellation kills the statement
	// on the server; only if that does not work is the connection dropped.
	qctx, qcancel := context.WithCancel(context.WithoutCancel(ctx))
	defer qcancel()
	info := d.connInfo(conn)
	stop := context.AfterFunc(ctx, func() {
		if info == nil || info.id == 0 || !killQuery(info) {
			qcancel()
			return
		}
		t := time.AfterFunc(10*time.Second, qcancel)
		context.AfterFunc(qctx, func() { t.Stop() })
	})
	defer stop()

	for i, stmt := range stmts {
		if ctx.Err() != nil {
			break
		}
		err := mysqlStatement(qctx, conn, stmt, res)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var me *mysql.MySQLError
		if errors.As(err, &me) {
			res.Messages = append(res.Messages, protocol.Message{Kind: "error", Text: formatMySQLError(me), After: len(res.Sets)})
			break
		}
		if i == 0 && errors.Is(err, sqldriver.ErrBadConn) {
			return nil, sqldriver.ErrBadConn // nothing ran; safe to retry
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func (mysqlDriver) connInfo(conn *sql.Conn) *mysqlConnInfo {
	var info *mysqlConnInfo
	_ = conn.Raw(func(dc any) error {
		if v, ok := mysqlConns.Load(dc); ok {
			info = v.(*mysqlConnInfo)
		}
		return nil
	})
	return info
}

func killQuery(info *mysqlConnInfo) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := info.connector.Connect(ctx)
	if err != nil {
		return false
	}
	defer c.Close()
	ex, ok := c.(sqldriver.ExecerContext)
	if !ok {
		return false
	}
	_, err = ex.ExecContext(ctx, "KILL QUERY "+strconv.FormatInt(info.id, 10), nil)
	return err == nil
}

// mysqlReturnsRows guesses whether a statement produces result sets. Others
// are run with Exec, which reports the affected row count.
func mysqlReturnsRows(stmt string) bool {
	for _, t := range mysqlDialect.Lex.Tokenize(stmt) {
		switch t.Kind {
		case sqlcomplete.Space, sqlcomplete.Comment:
			continue
		case sqlcomplete.Punct:
			return t.Is('(')
		}
		switch t.Upper() {
		case "SELECT", "SHOW", "DESC", "DESCRIBE", "EXPLAIN", "WITH", "TABLE", "VALUES",
			"CALL", "HELP", "CHECK", "CHECKSUM", "ANALYZE", "OPTIMIZE", "REPAIR", "EXECUTE":
			return true
		}
		return false
	}
	return false
}

func mysqlStatement(ctx context.Context, conn *sql.Conn, stmt string, res *protocol.Result) error {
	addMsg := func(text string) {
		res.Messages = append(res.Messages, protocol.Message{Kind: "rows_affected", Text: text, After: len(res.Sets)})
	}
	if !mysqlReturnsRows(stmt) {
		r, err := conn.ExecContext(ctx, stmt)
		if err != nil {
			return err
		}
		n, _ := r.RowsAffected()
		if n == 1 {
			addMsg("Query OK, 1 row affected")
		} else {
			addMsg(fmt.Sprintf("Query OK, %d rows affected", n))
		}
		return nil
	}
	rows, err := conn.QueryContext(ctx, stmt)
	if err != nil {
		return err
	}
	defer rows.Close()
	for {
		if cols, _ := rows.Columns(); len(cols) > 0 {
			rs, err := ScanResultSet(rows, mysqlValue)
			if err != nil {
				return err
			}
			res.Sets = append(res.Sets, rs)
			addMsg(rowCount(int64(len(rs.Rows))))
		}
		if !rows.NextResultSet() {
			break
		}
	}
	return rows.Err()
}

// mysqlValue converts scanned values. Numbers stay exact; binary data is
// shown as 0x...; everything else as the server's text.
func mysqlValue(dbType string, v any) any {
	b, ok := v.([]byte)
	if !ok {
		return GenericValue(dbType, v)
	}
	switch strings.TrimPrefix(dbType, "UNSIGNED ") {
	case "DECIMAL", "BIGINT", "INT", "MEDIUMINT", "SMALLINT", "TINYINT", "YEAR", "FLOAT", "DOUBLE":
		if json.Valid(b) {
			return json.Number(b)
		}
	case "BINARY", "VARBINARY", "BLOB", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB", "BIT", "GEOMETRY":
		return "0x" + strings.ToUpper(hex.EncodeToString(b))
	}
	return string(b)
}

// formatMySQLError renders an error like the mysql client.
func formatMySQLError(e *mysql.MySQLError) string {
	if e.SQLState != [5]byte{} {
		return fmt.Sprintf("ERROR %d (%s): %s", e.Number, e.SQLState[:], e.Message)
	}
	return fmt.Sprintf("ERROR %d: %s", e.Number, e.Message)
}
