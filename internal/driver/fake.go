//go:build fakedb

// A fake in-memory database for exercising the CLI, daemon and interactive
// mode without a server. Only compiled with -tags fakedb.
//
//	dbc conn add f --driver fake --host anything
//
// Statements (separated by ';' or GO lines):
//
//	SELECT ... FROM <table>   rows of a built-in table
//	SELECT <anything else>    echoes the statement
//	USE <db>                  changes the current database
//	PRINT <text>              notice
//	ERROR <text>              server error
//	SLEEP <duration>          waits (cancellable)
package driver

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

func init() {
	sql.Register("dbcfake", fakeSQL{})
	Register(fakeDriver{})
}

type fakeSQL struct{}

func (fakeSQL) Open(string) (sqldriver.Conn, error) { return &fakeConn{db: "Shop"}, nil }

type fakeConn struct{ db string }

func (c *fakeConn) Prepare(string) (sqldriver.Stmt, error) { return nil, errors.New("not supported") }
func (c *fakeConn) Close() error                           { return nil }
func (c *fakeConn) Begin() (sqldriver.Tx, error)           { return nil, errors.New("not supported") }
func (c *fakeConn) Ping(context.Context) error             { return nil }

type fakeDriver struct{}

func (fakeDriver) Name() string          { return "fake" }
func (fakeDriver) SQLDriverName() string { return "dbcfake" }
func (fakeDriver) DefaultPort() int      { return 0 }
func (fakeDriver) BuildDSN(c *config.Connection, _ string) (string, error) {
	return "fake://" + c.Host, nil
}
func (fakeDriver) Dialect() sqlcomplete.Dialect { return mssqlDriver{}.Dialect() }

var fakeTables = []protocol.Object{
	{Schema: "dbo", Name: "Customers", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
		{Name: "CustomerId", Type: "int"}, {Name: "Name", Type: "nvarchar(100)", Nullable: true}, {Name: "Email", Type: "nvarchar(200)", Nullable: true}}},
	{Schema: "dbo", Name: "Orders", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
		{Name: "OrderId", Type: "int"}, {Name: "CustomerId", Type: "int"}, {Name: "Total", Type: "decimal(10,2)"}}},
	{Schema: "dbo", Name: "Order Details", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
		{Name: "OrderId", Type: "int"}, {Name: "Qty", Type: "int"}}},
	{Schema: "sales", Name: "Regions", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
		{Name: "RegionId", Type: "int"}, {Name: "RegionName", Type: "nvarchar(50)"}}},
	{Schema: "dbo", Name: "usp_Report", Kind: protocol.KindProcedure},
}

func n(s string) json.Number { return json.Number(s) }

var fakeRows = map[string][][]any{
	"Customers": {{n("1"), "Alice", "alice@example.com"}, {n("2"), "Bob", nil}},
	"Orders":    {{n("10"), n("1"), n("99.50")}, {n("11"), n("2"), n("12.00")}},
}

func withFake(conn *sql.Conn, fn func(*fakeConn) error) error {
	return conn.Raw(func(dc any) error { return fn(dc.(*fakeConn)) })
}

func (fakeDriver) Catalog(ctx context.Context, conn *sql.Conn) (*protocol.Catalog, error) {
	cat := &protocol.Catalog{DefaultSchema: "dbo", Databases: []string{"master", "Shop", "Archive"},
		Schemas: []string{"dbo", "sales"}, Objects: fakeTables, Loaded: time.Now()}
	err := withFake(conn, func(c *fakeConn) error { cat.Database = c.db; return nil })
	return cat, err
}

func (fakeDriver) Execute(ctx context.Context, conn *sql.Conn, query string) (*protocol.Result, error) {
	res := &protocol.Result{Sets: []protocol.ResultSet{}}
	msg := func(kind, text string) {
		res.Messages = append(res.Messages, protocol.Message{Kind: kind, Text: text, After: len(res.Sets)})
	}
	err := withFake(conn, func(c *fakeConn) error {
		for _, b := range splitBatches(query) {
			for _, stmt := range strings.Split(b.sql, ";") {
				stmt = strings.TrimSpace(stmt)
				if stmt == "" {
					continue
				}
				f := strings.Fields(stmt)
				switch strings.ToUpper(f[0]) {
				case "USE":
					c.db = strings.Trim(f[1], "[]")
					msg("notice", "Changed database context to '"+c.db+"'.")
				case "PRINT":
					msg("notice", strings.TrimSpace(stmt[5:]))
				case "ERROR":
					msg("error", "Msg 50000, Level 16, State 1, Line 1\n"+strings.TrimSpace(stmt[5:]))
				case "SLEEP":
					d, _ := time.ParseDuration(f[1])
					select {
					case <-time.After(d):
					case <-ctx.Done():
						return ctx.Err()
					}
				case "SELECT":
					res.Sets = append(res.Sets, fakeSelect(stmt))
					msg("rows_affected", fmt.Sprintf("(%d rows affected)", len(res.Sets[len(res.Sets)-1].Rows)))
				default:
					msg("error", "Msg 102, Level 15, State 1, Line 1\nIncorrect syntax near '"+f[0]+"'.")
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func fakeSelect(stmt string) protocol.ResultSet {
	toks := sqlcomplete.Tokenize(stmt)
	for i, t := range toks {
		if t.Upper() != "FROM" {
			continue
		}
		for _, u := range toks[i+1:] {
			if !u.IsIdent() {
				continue
			}
			for _, o := range fakeTables {
				if strings.EqualFold(o.Name, u.Ident()) {
					rs := protocol.ResultSet{Rows: fakeRows[o.Name]}
					for _, c := range o.Columns {
						rs.Columns = append(rs.Columns, protocol.Column{Name: c.Name, Type: c.Type})
					}
					if rs.Rows == nil {
						rs.Rows = [][]any{}
					}
					return rs
				}
			}
		}
	}
	return protocol.ResultSet{Columns: []protocol.Column{{Name: "statement"}}, Rows: [][]any{{stmt}}}
}
