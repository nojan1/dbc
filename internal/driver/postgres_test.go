package driver

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nojan1/dbc/internal/config"
)

func TestPostgresDSN(t *testing.T) {
	d, err := Get("pg")
	if err != nil || d.Name() != "postgres" {
		t.Fatalf("alias: %v %v", d, err)
	}
	cases := []struct {
		c    config.Connection
		pw   string
		want string
	}{
		{config.Connection{Host: "db", User: "app", Database: "shop"}, "p@ss/word",
			"postgres://app:p%40ss%2Fword@db/shop?application_name=dbc"},
		{config.Connection{Host: "db", Port: 6543, Params: map[string]string{"sslmode": "require"}}, "",
			"postgres://db:6543?application_name=dbc&sslmode=require"},
		{config.Connection{Host: "/run/postgresql", Port: 5433, Database: "x"}, "",
			"postgres:///x?application_name=dbc&host=%2Frun%2Fpostgresql&port=5433"},
		{config.Connection{}, "secret", "postgres:?application_name=dbc&password=secret"},
	}
	for _, tc := range cases {
		got, err := d.BuildDSN(&tc.c, tc.pw)
		if err != nil || got != tc.want {
			t.Errorf("%+v: got %q (%v) want %q", tc.c, got, err, tc.want)
		}
	}
}

func TestPostgresValues(t *testing.T) {
	cases := []struct {
		oid  uint32
		raw  []byte
		want any
	}{
		{pgtype.Int8OID, []byte("9007199254740993"), json.Number("9007199254740993")},
		{pgtype.NumericOID, []byte("12.50"), json.Number("12.50")},
		{pgtype.NumericOID, []byte("NaN"), "NaN"},
		{pgtype.Float8OID, []byte("-Infinity"), "-Infinity"},
		{pgtype.BoolOID, []byte("t"), true},
		{pgtype.BoolOID, []byte("f"), false},
		{pgtype.TextOID, nil, nil},
		{pgtype.TextOID, []byte(""), ""},
		{pgtype.JSONBOID, []byte(`{"a": 1}`), `{"a": 1}`},
	}
	for _, tc := range cases {
		if got := pgValue(tc.oid, tc.raw); got != tc.want {
			t.Errorf("%d %q: got %#v want %#v", tc.oid, tc.raw, got, tc.want)
		}
	}
}

func TestPostgresErrorFormat(t *testing.T) {
	e := &pgconn.PgError{Severity: "ERROR", Message: `column "nme" does not exist`, Position: 18,
		Hint: "Perhaps you meant name."}
	got := formatPgError(e, "SELECT 1;\nSELECT\tnme FROM t")
	want := "ERROR:  column \"nme\" does not exist\n" +
		"LINE 2: SELECT nme FROM t\n" +
		"               ^\n" +
		"HINT:  Perhaps you meant name."
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := formatPgError(&pgconn.PgError{Severity: "ERROR", Message: "x", Position: 99}, "short"); got != "ERROR:  x" {
		t.Errorf("out of range position: %q", got)
	}
}
