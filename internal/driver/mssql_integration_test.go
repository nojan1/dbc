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

// Runs against a real SQL Server when DBC_TEST_MSSQL_DSN is set, e.g. with
//
//	podman run -d --name dbc-mssql -e ACCEPT_EULA=Y -e 'MSSQL_SA_PASSWORD=Dbc_Test_Pw1!' \
//	    -p 127.0.0.1:14330:1433 mcr.microsoft.com/mssql/server:2022-latest
//	DBC_TEST_MSSQL_DSN='sqlserver://sa:Dbc_Test_Pw1%21@127.0.0.1:14330?TrustServerCertificate=true' \
//	    go test ./internal/driver
func msConn(t *testing.T) (*sql.Conn, mssqlDriver) {
	dsn := os.Getenv("DBC_TEST_MSSQL_DSN")
	if dsn == "" {
		t.Skip("DBC_TEST_MSSQL_DSN not set")
	}
	d := mssqlDriver{}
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

func msExec(t *testing.T, conn *sql.Conn, d mssqlDriver, q string) *protocol.Result {
	t.Helper()
	res, err := d.Execute(context.Background(), conn, q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return res
}

func TestMSSQLIntegration(t *testing.T) {
	conn, d := msConn(t)
	res := msExec(t, conn, d, `
CREATE TABLE #t(id int IDENTITY, name nvarchar(20), amount decimal(12,2), big bigint,
  g uniqueidentifier, raw varbinary(4), at datetime2, flag bit)
GO
INSERT INTO #t(name, amount, big, g, raw, at, flag)
VALUES (N'漢字', 1.50, 9007199254740993, 'F2CFF728-148C-44DD-A9CF-20386DE6BD28', 0x00FF, '2026-01-02T03:04:05.1234567', 1)
GO 2
PRINT 'hello';
RAISERROR('warn %d', 10, 1, 7);
SELECT * FROM #t WHERE id = 1;
RAISERROR('boom', 16, 1);
SELECT COUNT(*) AS n FROM #t`)
	if len(res.Sets) != 2 {
		t.Fatalf("sets: %d %+v", len(res.Sets), res.Messages)
	}
	row := res.Sets[0].Rows[0]
	want := []any{json.Number("1"), "漢字", json.Number("1.50"), json.Number("9007199254740993"),
		"F2CFF728-148C-44DD-A9CF-20386DE6BD28", "0x00FF", "2026-01-02 03:04:05.1234567", true}
	for i := range want {
		if row[i] != want[i] {
			t.Errorf("column %s: got %#v want %#v", res.Sets[0].Columns[i].Name, row[i], want[i])
		}
	}
	if res.Sets[1].Rows[0][0] != json.Number("2") {
		t.Errorf("GO 2 did not run twice: %v", res.Sets[1].Rows)
	}
	var msgs []string
	for _, m := range res.Messages {
		msgs = append(msgs, m.Kind+": "+m.Text)
	}
	got := strings.Join(msgs, "|")
	for _, w := range []string{"notice: hello", "notice: warn 7", "error: Msg 50000, Level 16, State 1, Line 4\nboom"} {
		if !strings.Contains(got, w) {
			t.Errorf("messages %q lack %q", msgs, w)
		}
	}

	// A cancelled batch leaves the session and its transaction usable.
	msExec(t, conn, d, "BEGIN TRAN; INSERT INTO #t(name) VALUES ('tx')")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := d.Execute(ctx, conn, "WAITFOR DELAY '00:00:10'"); err == nil {
		t.Fatal("expected cancellation")
	}
	res = msExec(t, conn, d, "SELECT @@TRANCOUNT AS tc, COUNT(*) AS n FROM #t; ROLLBACK")
	if r := res.Sets[0].Rows[0]; r[0] != json.Number("1") || r[1] != json.Number("3") {
		t.Errorf("after cancel: %v", r)
	}
}

func TestMSSQLCatalog(t *testing.T) {
	conn, d := msConn(t)
	msExec(t, conn, d, `
IF SCHEMA_ID('dbc_test') IS NOT NULL BEGIN
  DROP VIEW IF EXISTS dbc_test.v; DROP TABLE IF EXISTS dbc_test.Items;
  DROP PROCEDURE IF EXISTS dbc_test.p; DROP FUNCTION IF EXISTS dbc_test.tf; DROP SCHEMA dbc_test
END
GO
CREATE SCHEMA dbc_test
GO
CREATE TABLE dbc_test.Items(id int NOT NULL, label nvarchar(20), price decimal(8,2), blob varbinary(max))
GO
CREATE VIEW dbc_test.v AS SELECT id FROM dbc_test.Items
GO
CREATE PROCEDURE dbc_test.p AS SELECT 1
GO
CREATE FUNCTION dbc_test.tf() RETURNS TABLE AS RETURN SELECT 1 AS x`)
	t.Cleanup(func() {
		msExec(t, conn, d, "DROP VIEW dbc_test.v; DROP TABLE dbc_test.Items; DROP PROCEDURE dbc_test.p; DROP FUNCTION dbc_test.tf; DROP SCHEMA dbc_test")
	})
	cat, err := d.Catalog(context.Background(), conn)
	if err != nil {
		t.Fatal(err)
	}
	if cat.Database == "" || cat.DefaultSchema != "dbo" {
		t.Errorf("catalog header: %q %q", cat.Database, cat.DefaultSchema)
	}
	kinds := map[string]string{}
	for _, o := range cat.Objects {
		if o.Schema != "dbc_test" {
			continue
		}
		kinds[o.Name] = o.Kind
		if o.Name == "Items" {
			want := []protocol.CatalogColumn{
				{Name: "id", Type: "int"}, {Name: "label", Type: "nvarchar(20)", Nullable: true},
				{Name: "price", Type: "decimal(8,2)", Nullable: true}, {Name: "blob", Type: "varbinary(max)", Nullable: true},
			}
			if len(o.Columns) != len(want) {
				t.Fatalf("columns: %+v", o.Columns)
			}
			for i := range want {
				if o.Columns[i] != want[i] {
					t.Errorf("column %d: got %+v want %+v", i, o.Columns[i], want[i])
				}
			}
		}
	}
	for k, v := range map[string]string{"Items": "table", "v": "view", "p": "procedure", "tf": "table function"} {
		if kinds[k] != v {
			t.Errorf("%s: got kind %q want %q", k, kinds[k], v)
		}
	}
	if len(cat.Databases) == 0 || !contains(cat.Schemas, "dbc_test") {
		t.Errorf("databases %v schemas %v", cat.Databases, cat.Schemas)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
