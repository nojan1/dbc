package driver

import (
	"encoding/json"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/nojan1/dbc/internal/config"
)

func TestMySQLDSN(t *testing.T) {
	d, err := Get("MariaDB")
	if err != nil || d.Name() != "mysql" {
		t.Fatalf("alias: %v %v", d, err)
	}
	cases := []struct {
		c    config.Connection
		pw   string
		want string
	}{
		{config.Connection{Host: "db", User: "app", Database: "shop"}, "p@ss:w/rd",
			"app:p@ss:w/rd@tcp(db:3306)/shop?connectionAttributes=program_name%3Adbc"},
		{config.Connection{Host: "::1", Port: 3307, Params: map[string]string{"tls": "true", "sql_mode": "'ANSI'"}}, "",
			"tcp([::1]:3307)/?connectionAttributes=program_name%3Adbc&sql_mode=%27ANSI%27&tls=true"},
		{config.Connection{Host: "/run/mysqld/mysqld.sock", User: "me"}, "",
			"me@unix(/run/mysqld/mysqld.sock)/?connectionAttributes=program_name%3Adbc"},
		{config.Connection{}, "", "tcp(localhost:3306)/?connectionAttributes=program_name%3Adbc"},
	}
	for _, tc := range cases {
		got, err := d.BuildDSN(&tc.c, tc.pw)
		if err != nil || got != tc.want {
			t.Errorf("%+v: got %q (%v) want %q", tc.c, got, err, tc.want)
			continue
		}
		cfg, err := mysql.ParseDSN(got)
		if err != nil || cfg.Passwd != tc.pw {
			t.Errorf("%q does not round-trip: %v %q", got, err, cfg.Passwd)
		}
	}
	if _, err := d.BuildDSN(&config.Connection{Params: map[string]string{"tls": "bogus"}}, ""); err == nil {
		t.Error("invalid param accepted")
	}
}

func TestMySQLValues(t *testing.T) {
	cases := []struct {
		typ  string
		v    any
		want any
	}{
		{"UNSIGNED BIGINT", []byte("18446744073709551615"), json.Number("18446744073709551615")},
		{"DECIMAL", []byte("1.50"), json.Number("1.50")},
		{"INT", int64(7), json.Number("7")},
		{"DOUBLE", 2.5, json.Number("2.5")},
		{"VARBINARY", []byte{1, 0xab}, "0x01AB"},
		{"BIT", []byte{5}, "0x05"},
		{"VARCHAR", []byte("x"), "x"},
		{"JSON", []byte(`{"a": 1}`), `{"a": 1}`},
		{"TEXT", nil, nil},
	}
	for _, tc := range cases {
		if got := mysqlValue(tc.typ, tc.v); got != tc.want {
			t.Errorf("%s %v: got %#v want %#v", tc.typ, tc.v, got, tc.want)
		}
	}
}

func TestMySQLReturnsRows(t *testing.T) {
	for stmt, want := range map[string]bool{
		"SELECT 1": true, " /* c */ select 1": true, "(SELECT 1) UNION (SELECT 2)": true,
		"SHOW TABLES": true, "CALL p()": true, "WITH x AS (SELECT 1) SELECT * FROM x": true,
		"INSERT INTO t VALUES (1)": false, "UPDATE t SET a = 1": false, "USE db": false,
		"# c\nDELETE FROM t": false,
	} {
		if got := mysqlReturnsRows(stmt); got != want {
			t.Errorf("%q: got %v", stmt, got)
		}
	}
}

func TestMySQLError(t *testing.T) {
	e := &mysql.MySQLError{Number: 1146, SQLState: [5]byte{'4', '2', 'S', '0', '2'}, Message: "Table 'a.b' doesn't exist"}
	if got := formatMySQLError(e); got != "ERROR 1146 (42S02): Table 'a.b' doesn't exist" {
		t.Errorf("got %q", got)
	}
}
