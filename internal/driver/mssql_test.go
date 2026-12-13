package driver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nojan1/dbc/internal/config"
)

func TestMSSQLDSN(t *testing.T) {
	d := mssqlDriver{}
	cases := []struct {
		c    config.Connection
		pw   string
		want string
	}{
		{config.Connection{Host: "db.local", User: "sa", Database: "Sales"}, "p@ss:w/rd",
			"sqlserver://sa:p%40ss%3Aw%2Frd@db.local?app+name=dbc&database=Sales"},
		{config.Connection{Host: `srv\SQLEXPRESS`, User: "u"}, "x",
			"sqlserver://u:x@srv/SQLEXPRESS?app+name=dbc"},
		{config.Connection{Host: "h", Port: 14330, Params: map[string]string{"encrypt": "disable"}}, "",
			"sqlserver://h:14330?app+name=dbc&encrypt=disable"},
	}
	for _, c := range cases {
		got, err := d.BuildDSN(&c.c, c.pw)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
	if _, err := d.BuildDSN(&config.Connection{}, ""); err == nil {
		t.Error("expected error without host")
	}
}

func TestMSSQLValues(t *testing.T) {
	ts := time.Date(2024, 5, 6, 7, 8, 9, 123000000, time.FixedZone("", 2*3600))
	cases := []struct {
		typ  string
		in   any
		want any
	}{
		{"DECIMAL", []byte("12.50"), json.Number("12.50")},
		{"MONEY", []byte("-3.1400"), json.Number("-3.1400")},
		{"VARBINARY", []byte{0xde, 0xad}, "0xDEAD"},
		{"UNIQUEIDENTIFIER", []byte{0x67, 0x45, 0x23, 0x01, 0xab, 0x89, 0xef, 0xcd, 1, 2, 3, 4, 5, 6, 7, 8},
			"01234567-89AB-CDEF-0102-030405060708"},
		{"DATE", ts, "2024-05-06"},
		{"DATETIME2", ts, "2024-05-06 07:08:09.123"},
		{"DATETIMEOFFSET", ts, "2024-05-06 07:08:09.123 +02:00"},
		{"INT", int64(5), json.Number("5")},
		{"FLOAT", 1.5, json.Number("1.5")},
		{"BIT", true, true},
		{"NVARCHAR", "hi", "hi"},
		{"INT", nil, nil},
	}
	for _, c := range cases {
		if got := mssqlValue(c.typ, c.in); got != c.want {
			t.Errorf("%s %v: got %#v want %#v", c.typ, c.in, got, c.want)
		}
	}
}

func TestSplitBatches(t *testing.T) {
	script := "CREATE TABLE t (a int)\r\ngo\r\nINSERT t VALUES (1)\n  GO 3  \n\nGO\nSELECT 'GO'\nselect 1 -- GO\nGO -- done\n"
	got := splitBatches(script)
	want := []batch{
		{"CREATE TABLE t (a int)\r", 1},
		{"INSERT t VALUES (1)", 3},
		{"SELECT 'GO'\nselect 1 -- GO", 1},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d batches: %#v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("batch %d: got %#v want %#v", i, got[i], want[i])
		}
	}
	if b := splitBatches("SELECT 1"); len(b) != 1 || b[0].sql != "SELECT 1" {
		t.Errorf("single batch: %#v", b)
	}
	if b := splitBatches("SELECT 1\nGO 0\n"); len(b) != 0 {
		t.Errorf("GO 0 should skip the batch: %#v", b)
	}
}
