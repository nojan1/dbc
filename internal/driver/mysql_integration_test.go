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

// Runs against a real MySQL or MariaDB server when DBC_TEST_MYSQL_DSN is set
// (go-sql-driver format), e.g.
//
//	DBC_TEST_MYSQL_DSN='root:secret@tcp(127.0.0.1:3306)/test' go test ./internal/driver
func myConn(t *testing.T) (*sql.Conn, mysqlDriver) {
	dsn := os.Getenv("DBC_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DBC_TEST_MYSQL_DSN not set")
	}
	d := mysqlDriver{}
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

func myExec(t *testing.T, conn *sql.Conn, d mysqlDriver, q string) *protocol.Result {
	t.Helper()
	res, err := d.Execute(context.Background(), conn, q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	for _, m := range res.Messages {
		if m.Kind == "error" && !strings.Contains(q, "nope") {
			t.Fatalf("%s: %s", q, m.Text)
		}
	}
	return res
}

func TestMySQLIntegration(t *testing.T) {
	conn, d := myConn(t)
	myExec(t, conn, d, "DROP TABLE IF EXISTS dbc_things; DROP PROCEDURE IF EXISTS dbc_p")
	t.Cleanup(func() { myExec(t, conn, d, "DROP TABLE IF EXISTS dbc_things; DROP PROCEDURE IF EXISTS dbc_p") })

	res := myExec(t, conn, d, `
		CREATE TABLE dbc_things(id int PRIMARY KEY, name varchar(20), price decimal(8,2), big bigint unsigned, raw varbinary(4));
		INSERT INTO dbc_things VALUES (1, 'it\'s; "x"', 1.50, 18446744073709551615, 0x00ff), (2, NULL, NULL, NULL, NULL); # comment;
		DELIMITER //
		CREATE PROCEDURE dbc_p()
		BEGIN
		  SELECT id FROM dbc_things ORDER BY id;
		  SELECT COUNT(*) AS n FROM dbc_things;
		END //
		DELIMITER ;
		SELECT * FROM dbc_things ORDER BY id;
		CALL dbc_p();
		UPDATE dbc_things SET price = 2 WHERE id > 0`)
	if len(res.Sets) != 3 {
		t.Fatalf("sets: %d", len(res.Sets))
	}
	row := res.Sets[0].Rows[0]
	if row[1] != `it's; "x"` || row[2] != json.Number("1.50") || row[3] != json.Number("18446744073709551615") || row[4] != "0x00FF" {
		t.Errorf("row: %#v", row)
	}
	if res.Sets[0].Rows[1][1] != nil || res.Sets[2].Rows[0][0] != json.Number("2") {
		t.Errorf("sets: %#v", res.Sets)
	}
	var msgs []string
	for _, m := range res.Messages {
		msgs = append(msgs, m.Text)
	}
	want := "Query OK, 0 rows affected|Query OK, 2 rows affected|Query OK, 0 rows affected|(2 rows)|(2 rows)|(1 row)|Query OK, 2 rows affected"
	if strings.Join(msgs, "|") != want {
		t.Errorf("messages:\n%q\nwant %q", msgs, want)
	}

	// The first error stops the script; earlier results are kept.
	res = myExec(t, conn, d, "SELECT 1; SELECT nope FROM dbc_things; SELECT 2")
	last := res.Messages[len(res.Messages)-1]
	if len(res.Sets) != 1 || last.Kind != "error" || !strings.HasPrefix(last.Text, "ERROR 1054 (42S22): Unknown column 'nope'") {
		t.Errorf("error result: %d sets, %+v", len(res.Sets), res.Messages)
	}

	// A cancelled statement is killed on the server; the connection and the
	// open transaction survive.
	id := myExec(t, conn, d, "BEGIN; INSERT INTO dbc_things VALUES (3, 'tx', 0, 0, NULL); SELECT CONNECTION_ID()").Sets[0].Rows[0][0]
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := d.Execute(ctx, conn, "SELECT SLEEP(10)"); err == nil {
		t.Fatal("expected cancellation")
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("cancellation took %s", time.Since(start))
	}
	res = myExec(t, conn, d, "SELECT CONNECTION_ID(), COUNT(*) FROM dbc_things; ROLLBACK")
	if got := res.Sets[0].Rows[0]; got[0] != id || got[1] != json.Number("3") {
		t.Errorf("after cancel: %v (connection %v)", got, id)
	}
}

func TestMySQLCatalog(t *testing.T) {
	conn, d := myConn(t)
	myExec(t, conn, d, `
		DROP TABLE IF EXISTS dbc_items; DROP VIEW IF EXISTS dbc_v; DROP FUNCTION IF EXISTS dbc_f;
		CREATE TABLE dbc_items(id int NOT NULL, label varchar(20));
		CREATE VIEW dbc_v AS SELECT id FROM dbc_items;
		CREATE FUNCTION dbc_f(i int) RETURNS int DETERMINISTIC RETURN i + 1`)
	t.Cleanup(func() {
		myExec(t, conn, d, "DROP TABLE IF EXISTS dbc_items; DROP VIEW IF EXISTS dbc_v; DROP FUNCTION IF EXISTS dbc_f")
	})
	cat, err := d.Catalog(context.Background(), conn)
	if err != nil {
		t.Fatal(err)
	}
	if cat.Database == "" || cat.SearchPath[0] != cat.Database {
		t.Errorf("catalog header: %q %v", cat.Database, cat.SearchPath)
	}
	kinds := map[string]string{}
	for _, o := range cat.Objects {
		kinds[o.Name] = o.Kind
		if o.Name == "dbc_items" {
			// MariaDB and MySQL < 8 include a display width: int(11).
			want := []protocol.CatalogColumn{{Name: "id", Type: "int"}, {Name: "label", Type: "varchar(20)", Nullable: true}}
			if len(o.Columns) == 2 {
				o.Columns[0].Type = strings.TrimSuffix(o.Columns[0].Type, "(11)")
			}
			if len(o.Columns) != 2 || o.Columns[0] != want[0] || o.Columns[1] != want[1] {
				t.Errorf("columns: %+v", o.Columns)
			}
		}
	}
	for k, v := range map[string]string{"dbc_items": "table", "dbc_v": "view", "dbc_f": "function"} {
		if kinds[k] != v {
			t.Errorf("%s: got kind %q want %q", k, kinds[k], v)
		}
	}
}
