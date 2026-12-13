package driver

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nojan1/dbc/internal/protocol"
)

// Runs against a real server when DBC_TEST_POSTGRES_DSN is set, e.g.
//
//	DBC_TEST_POSTGRES_DSN='postgres://postgres@localhost/postgres' go test ./internal/driver
func pgConn(t *testing.T) (*sql.Conn, postgresDriver) {
	dsn := os.Getenv("DBC_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("DBC_TEST_POSTGRES_DSN not set")
	}
	d := postgresDriver{}
	db, err := Open(d, dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, d
}

func pgExec(t *testing.T, conn *sql.Conn, d postgresDriver, q string) *protocol.Result {
	t.Helper()
	res, err := d.Execute(context.Background(), conn, q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return res
}

func msgs(res *protocol.Result) []string {
	var out []string
	for _, m := range res.Messages {
		out = append(out, m.Kind+": "+m.Text)
	}
	return out
}

func TestPostgresIntegration(t *testing.T) {
	conn, d := pgConn(t)
	pgExec(t, conn, d, `CREATE TEMP TABLE "Things"(id int PRIMARY KEY, name text, price numeric(8,2), ok bool)`)

	res := pgExec(t, conn, d, `
		INSERT INTO "Things" VALUES (1, 'a', 1.50, true), (2, NULL, NULL, false);
		SELECT * FROM "Things" ORDER BY id;
		DO $$ BEGIN RAISE NOTICE 'hi; there'; END $$;
		SELECT 1 AS one WHERE false;`)
	if len(res.Sets) != 2 {
		t.Fatalf("sets: %d", len(res.Sets))
	}
	rows := res.Sets[0].Rows
	if len(rows) != 2 || rows[0][2] != json.Number("1.50") || rows[0][3] != true || rows[1][1] != nil {
		t.Errorf("rows: %#v", rows)
	}
	if res.Sets[0].Columns[2].Type != "numeric" {
		t.Errorf("columns: %+v", res.Sets[0].Columns)
	}
	want := []string{"rows_affected: INSERT 0 2", "rows_affected: (2 rows)", "notice: NOTICE:  hi; there",
		"rows_affected: DO", "rows_affected: (0 rows)"}
	if got := msgs(res); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("messages:\n%q\nwant\n%q", got, want)
	}

	// Errors are reported as messages; earlier statements' results are kept.
	res = pgExec(t, conn, d, "SELECT 1; SELECT nope FROM \"Things\"; SELECT 2")
	got := msgs(res)
	if len(res.Sets) != 1 || len(got) != 2 || !strings.HasPrefix(got[1], `error: ERROR:  column "nope" does not exist`) ||
		!strings.Contains(got[1], "\nLINE 1: SELECT 1; SELECT nope") {
		t.Errorf("error result: %d sets, %q", len(res.Sets), got)
	}

	// A cancelled statement leaves the session (and the transaction) usable.
	pid := pgExec(t, conn, d, "BEGIN; SELECT pg_backend_pid()").Sets[0].Rows[0][0]
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := d.Execute(ctx, conn, "SELECT pg_sleep(10)"); err == nil {
		t.Fatal("expected cancellation")
	}
	res = pgExec(t, conn, d, "SELECT 1; ROLLBACK; SELECT pg_backend_pid()")
	if got := msgs(res); !strings.HasPrefix(got[0], "error: ERROR:  current transaction is aborted") {
		t.Errorf("transaction not kept: %q", got)
	}
	res = pgExec(t, conn, d, "ROLLBACK; SELECT pg_backend_pid()")
	if len(res.Sets) != 1 || res.Sets[0].Rows[0][0] != pid {
		t.Errorf("after cancel: %#v %q", res.Sets, msgs(res))
	}
}

func TestPostgresCatalog(t *testing.T) {
	conn, d := pgConn(t)
	pgExec(t, conn, d, `
		DROP SCHEMA IF EXISTS dbc_test CASCADE;
		CREATE SCHEMA dbc_test;
		CREATE TABLE dbc_test."Items"(id int NOT NULL, label varchar(20));
		CREATE VIEW dbc_test.v AS SELECT id FROM dbc_test."Items";
		CREATE FUNCTION dbc_test.f(i int) RETURNS int LANGUAGE sql AS 'SELECT i';
		CREATE FUNCTION dbc_test.f(i text) RETURNS text LANGUAGE sql AS 'SELECT i';
		CREATE FUNCTION dbc_test.tf() RETURNS SETOF int LANGUAGE sql AS 'SELECT 1';
		CREATE PROCEDURE dbc_test.p() LANGUAGE sql AS 'SELECT 1';
		SET search_path = dbc_test, public;`)
	t.Cleanup(func() { pgExec(t, conn, d, "RESET search_path; DROP SCHEMA dbc_test CASCADE") })

	cat, err := d.Catalog(context.Background(), conn)
	if err != nil {
		t.Fatal(err)
	}
	if cat.Database == "" || cat.DefaultSchema != "dbc_test" || cat.SearchPath[0] != "dbc_test" {
		t.Errorf("catalog header: %q %q %v", cat.Database, cat.DefaultSchema, cat.SearchPath)
	}
	kinds := map[string]string{}
	for _, o := range cat.Objects {
		if o.Schema == "dbc_test" {
			if _, dup := kinds[o.Name]; dup {
				t.Errorf("duplicate %s", o.Name)
			}
			kinds[o.Name] = o.Kind
			if o.Name == "Items" {
				want := []protocol.CatalogColumn{{Name: "id", Type: "integer"}, {Name: "label", Type: "character varying(20)", Nullable: true}}
				if len(o.Columns) != 2 || o.Columns[0] != want[0] || o.Columns[1] != want[1] {
					t.Errorf("columns: %+v", o.Columns)
				}
			}
		}
	}
	want := map[string]string{"Items": "table", "v": "view", "f": "function", "tf": "table function", "p": "procedure"}
	for k, v := range want {
		if kinds[k] != v {
			t.Errorf("%s: got kind %q want %q", k, kinds[k], v)
		}
	}
}
