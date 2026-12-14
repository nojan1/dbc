package saved

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nojan1/dbc/internal/sqlcomplete"
)

func target(driver string) Target {
	d := sqlcomplete.Dialect{Lex: sqlcomplete.Permissive}
	switch driver {
	case "mssql":
		d = sqlcomplete.Dialect{Lex: sqlcomplete.Lex{Brackets: true},
			Quote: func(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" }}
	case "postgres":
		d = sqlcomplete.Dialect{Lex: sqlcomplete.Lex{DollarQuotes: true},
			Quote: func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }}
	case "mysql":
		d = sqlcomplete.Dialect{Lex: sqlcomplete.Lex{DoubleQuoteStrings: true, BackslashEscapes: true, HashComments: true},
			Quote: func(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }}
	}
	return Target{Driver: driver, Dialect: d}
}

const sample = `-- description: Orders for a customer
-- connection: prod

-- param: customer int
-- param: since date = 2026-01-01
-- param: status text?
-- just a comment: not a setting
SELECT * FROM Orders
WHERE CustomerId = :customer AND Created >= :since AND (:status IS NULL OR Status = :status)
`

func TestParse(t *testing.T) {
	q, err := Parse("orders/by-customer", sample)
	if err != nil {
		t.Fatal(err)
	}
	def := "2026-01-01"
	want := []Param{{Name: "customer", Type: "int"}, {Name: "since", Type: "date", Default: &def}, {Name: "status", Type: "text", Optional: true}}
	if q.Description != "Orders for a customer" || q.Connection != "prod" || !reflect.DeepEqual(q.Params, want) {
		t.Errorf("got %+v", q)
	}
	if !strings.HasPrefix(q.Body, "-- just a comment") {
		t.Errorf("body: %q", q.Body)
	}
	for _, bad := range []string{
		"-- param: x int\n-- param: x text\nSELECT :x",
		"-- param: x integer\nSELECT :x",
		"-- param: x list<bool>\nSELECT :x",
		"-- param: 1x int\nSELECT 1",
		"-- description: nothing else\n",
	} {
		if _, err := Parse("q", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRender(t *testing.T) {
	q, _ := Parse("q", sample)
	got, err := q.Render(target("mssql"), map[string]string{"customer": "42", "status": "it's"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "CustomerId = 42 AND Created >= '2026-01-01' AND (N'it''s' IS NULL OR Status = N'it''s')") {
		t.Errorf("got %s", got)
	}
	got, _ = q.Render(target("postgres"), map[string]string{"customer": "-1", "since": "2025-12-31"})
	if !strings.Contains(got, "CustomerId = (-1) AND Created >= '2025-12-31' AND (NULL IS NULL OR Status = NULL)") {
		t.Errorf("got %s", got)
	}
	for args, want := range map[string]string{
		"":                            "missing parameter: customer=int",
		"customer=x":                  `parameter customer: "x" is not an integer`,
		"customer=1 since=2026-13-01": `parameter since: "2026-13-01" is not a date`,
		"customer=1 nope=2":           `has no parameter "nope" (it has: customer, since, status)`,
	} {
		m := map[string]string{}
		for _, kv := range strings.Fields(args) {
			k, v, _ := strings.Cut(kv, "=")
			m[k] = v
		}
		if _, err := q.Render(target("mssql"), m); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v want %q", args, err, want)
		}
	}
}

func TestLiterals(t *testing.T) {
	cases := []struct{ driver, typ, in, want string }{
		{"mssql", "text", `a'b\c`, `N'a''b\c'`},
		{"postgres", "text", `a'b`, `'a''b'`},
		{"postgres", "text", `a'b\c`, `E'a''b\\c'`},
		{"mysql", "text", `\'; DROP TABLE x; --`, `'\\''; DROP TABLE x; --'`},
		{"mssql", "bool", "yes", "1"},
		{"postgres", "bool", "f", "FALSE"},
		{"mssql", "number", "+1.5e3", "1.5e3"},
		{"mssql", "number", "-.5", "(-.5)"},
		{"mssql", "int", "007", "7"},
		{"mssql", "ident", "sales.Order Details", "[sales].[Order Details]"},
		{"postgres", "ident", `we"ird`, `"we""ird"`},
		{"mysql", "ident", "t`x", "`t``x`"},
		{"mssql", "list<int>", "1, 2,3", "(1, 2, 3)"},
		{"postgres", "list<text>", "a,b'c", "('a', 'b''c')"},
		{"mssql", "timestamp", "2026-01-02T03:04:05.123+01:00", "'2026-01-02T03:04:05.123+01:00'"},
		{"mssql", "raw", "TOP 5", "TOP 5"},
	}
	for _, tc := range cases {
		got, err := literal(target(tc.driver), tc.typ, tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%s %s %q: got %q (%v) want %q", tc.driver, tc.typ, tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []struct{ typ, in string }{
		{"int", "1; DROP TABLE x"}, {"int", "1.5"}, {"number", "1e"}, {"number", "0x10"},
		{"date", "2026-01-02'; --"}, {"timestamp", "yesterday"}, {"bool", "maybe"},
		{"ident", "a..b"}, {"list<int>", "1,,2"}, {"text", "a\x00b"},
	} {
		if got, err := literal(target("mssql"), bad.typ, bad.in); err == nil {
			t.Errorf("%s %q accepted as %q", bad.typ, bad.in, got)
		}
	}
}

func TestPlaceholdersSkipStringsCommentsAndCasts(t *testing.T) {
	body := "SELECT :a, ':b', \"x:c\", x::int, [:d] -- :e\n/* :f */ FROM t WHERE y = :a AND z = :g"
	var names []string
	for _, ph := range placeholders(body, sqlcomplete.Permissive) {
		names = append(names, ph.name)
	}
	if !reflect.DeepEqual(names, []string{"a", "a", "g"}) {
		t.Errorf("got %v", names)
	}
	mysql := "SELECT @v := 1, :a # :b\n"
	names = nil
	for _, ph := range placeholders(mysql, target("mysql").Dialect.Lex) {
		names = append(names, ph.name)
	}
	if !reflect.DeepEqual(names, []string{"a"}) {
		t.Errorf("mysql: got %v", names)
	}
	// $$ bodies are left alone in PostgreSQL.
	if ph := placeholders("DO $$ BEGIN PERFORM :x; END $$", target("postgres").Dialect.Lex); len(ph) != 0 {
		t.Errorf("pg dollar: %v", ph)
	}
}

func TestCheck(t *testing.T) {
	q, _ := Parse("q", "-- param: a int\n-- param: unused text\nSELECT :a, :typo")
	if _, err := q.Check(sqlcomplete.Permissive); err == nil || !strings.Contains(err.Error(), ":typo") {
		t.Errorf("undeclared: %v", err)
	}
	q, _ = Parse("q", "-- param: a int\n-- param: unused text\nSELECT :a")
	if w, err := q.Check(sqlcomplete.Permissive); err != nil || len(w) != 1 {
		t.Errorf("warnings: %v %v", w, err)
	}
}

func TestDriverMismatch(t *testing.T) {
	q, _ := Parse("q", "-- driver: postgres\nSELECT now()")
	if _, err := q.Render(target("mssql"), nil); err == nil || !strings.Contains(err.Error(), "written for postgres") {
		t.Errorf("got %v", err)
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DBC_QUERIES_DIR", dir)
	if _, err := Save("reports/daily", "-- description: d\nSELECT 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Save("broken", "-- param: x nope\nSELECT 1"); err == nil {
		t.Fatal("saved invalid query")
	}
	os.WriteFile(filepath.Join(dir, "bad.sql"), []byte("-- param: x nope\nSELECT 1"), 0o600)
	list, err := List()
	if err != nil || len(list) != 2 || list[0].Name != "bad" || !strings.HasPrefix(list[0].Description, "(error:") || list[1].Name != "reports/daily" {
		t.Fatalf("list: %v %+v", err, list)
	}
	q, err := Load("reports/daily")
	if err != nil || q.Description != "d" {
		t.Fatalf("load: %v %+v", err, q)
	}
	for _, bad := range []string{"../x", "a//b", "/abs", "a/../b", ""} {
		if _, err := Load(bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if err := Remove("reports/daily"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "reports")); !os.IsNotExist(err) {
		t.Errorf("empty folder left behind")
	}
	if err := Remove("reports/daily"); err == nil {
		t.Error("removed twice")
	}
}

func TestSplitArgs(t *testing.T) {
	got, err := SplitArgs(`totals min=15 name='O Brien' x="a 'b'" ''`)
	want := []string{"totals", "min=15", "name=O Brien", "x=a 'b'", ""}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %q %v", got, err)
	}
	if _, err := SplitArgs(`a='b`); err == nil {
		t.Error("unterminated quote accepted")
	}
	conn, params, err := SplitRunArgs([]string{"a=1", "prod", "b=x=y", "c="})
	if err != nil || conn != "prod" || !reflect.DeepEqual(params, map[string]string{"a": "1", "b": "x=y", "c": ""}) {
		t.Errorf("got %q %v %v", conn, params, err)
	}
	for _, bad := range [][]string{{"p1", "p2"}, {"=x"}} {
		if _, _, err := SplitRunArgs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
