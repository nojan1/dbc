// Package driver adapts specific database engines to dbc. Adding an engine
// (postgres, mysql, ...) means implementing Driver and calling Register from
// an init function.
package driver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// Driver adapts one database engine.
type Driver interface {
	// Name is the identifier used in connection definitions, e.g. "mssql".
	Name() string
	// SQLDriverName is the database/sql driver to open DSNs with.
	SQLDriverName() string
	// DefaultPort is used when a connection does not specify one.
	DefaultPort() int
	// BuildDSN turns a connection definition into a DSN. The password has
	// already been resolved.
	BuildDSN(c *config.Connection, password string) (string, error)
	// Execute runs a batch of SQL on an open session.
	Execute(ctx context.Context, conn *sql.Conn, query string) (*protocol.Result, error)
	// Catalog lists schemas, tables, views, columns, ... of the current
	// database, for completion and describing objects. It must not change
	// session state.
	Catalog(ctx context.Context, conn *sql.Conn) (*protocol.Catalog, error)
	// Dialect describes keywords, quoting etc. for interactive mode.
	Dialect() sqlcomplete.Dialect
}

// Opener is implemented by drivers that need to configure the *sql.DB
// themselves (e.g. to install a notice handler) instead of using sql.Open.
type Opener interface {
	OpenDB(dsn string) (*sql.DB, error)
}

// Open opens a database for the driver.
func Open(d Driver, dsn string) (*sql.DB, error) {
	if o, ok := d.(Opener); ok {
		return o.OpenDB(dsn)
	}
	return sql.Open(d.SQLDriverName(), dsn)
}

var (
	registry = map[string]Driver{}
	aliases  = map[string]string{}
)

// Register makes a driver available, optionally under alternative names.
// It panics on duplicates.
func Register(d Driver, alias ...string) {
	if _, dup := registry[d.Name()]; dup {
		panic("driver registered twice: " + d.Name())
	}
	registry[d.Name()] = d
	for _, a := range alias {
		aliases[a] = d.Name()
	}
}

// Get looks up a driver by name or alias.
func Get(name string) (Driver, error) {
	if canon, ok := aliases[strings.ToLower(name)]; ok {
		name = canon
	}
	d, ok := registry[strings.ToLower(name)]
	if !ok {
		return nil, fmt.Errorf("unsupported driver %q (available: %v)", name, Names())
	}
	return d, nil
}

// Names lists the registered drivers.
func Names() []string {
	var n []string
	for k := range registry {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// DSN builds the DSN for a connection, resolving its password if needed.
func DSN(c *config.Connection) (string, error) {
	d, err := Get(c.Driver)
	if err != nil {
		return "", err
	}
	if c.DSN != "" {
		return c.DSN, nil
	}
	pw, err := c.ResolvePassword()
	if err != nil {
		return "", err
	}
	return d.BuildDSN(c, pw)
}

// ValueConverter maps a scanned value of a column to a wire value.
type ValueConverter func(dbType string, v any) any

// GenericValue converts common Go values produced by database/sql drivers
// into JSON-friendly wire values.
func GenericValue(_ string, v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case bool, string:
		return x
	case []byte:
		return string(x)
	case int64:
		return json.Number(strconv.FormatInt(x, 10))
	case int32:
		return json.Number(strconv.FormatInt(int64(x), 10))
	case int:
		return json.Number(strconv.Itoa(x))
	case uint64:
		return json.Number(strconv.FormatUint(x, 10))
	case float64:
		return floatValue(x, 64)
	case float32:
		return floatValue(float64(x), 32)
	case time.Time:
		return x.Format(time.RFC3339Nano)
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

func floatValue(f float64, bits int) any {
	s := strconv.FormatFloat(f, 'g', -1, bits)
	// NaN and Inf are not valid JSON numbers.
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return s
	}
	return json.Number(s)
}

// ScanResultSet reads all remaining rows of the current result set.
func ScanResultSet(rows *sql.Rows, conv ValueConverter) (protocol.ResultSet, error) {
	var rs protocol.ResultSet
	types, err := rows.ColumnTypes()
	if err != nil {
		return rs, err
	}
	rs.Columns = make([]protocol.Column, len(types))
	for i, t := range types {
		rs.Columns[i] = protocol.Column{Name: t.Name(), Type: t.DatabaseTypeName()}
	}
	rs.Rows = [][]any{}
	vals := make([]any, len(types))
	ptrs := make([]any, len(types))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return rs, err
		}
		row := make([]any, len(vals))
		for i, v := range vals {
			row[i] = conv(rs.Columns[i].Type, v)
		}
		rs.Rows = append(rs.Rows, row)
	}
	return rs, rows.Err()
}
