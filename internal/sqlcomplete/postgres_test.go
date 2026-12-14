package sqlcomplete

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nojan1/dbc/internal/protocol"
)

// A PostgreSQL-like dialect: lower-case folding, double quotes, unqualified
// functions, only a few reserved words.
var pgDialect = Dialect{
	Keywords:        strings.Fields("SELECT FROM WHERE JOIN AS CALL USER NAME TABLE"),
	Reserved:        strings.Fields("SELECT FROM WHERE JOIN AS USER TABLE"),
	Quote:           func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` },
	DefaultSchemas:  []string{"public"},
	SystemSchemas:   []string{"pg_catalog"},
	LowerCaseIdents: true,
	Lex:             Lex{DollarQuotes: true},
}

var pgCatalog = &protocol.Catalog{
	Database:   "app",
	SearchPath: []string{"app", "public"},
	Schemas:    []string{"app", "public", "other", "pg_catalog"},
	Objects: []protocol.Object{
		{Schema: "public", Name: "Users", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{col("id", "integer"), col("name", "text")}},
		{Schema: "app", Name: "orders", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{col("id", "integer")}},
		{Schema: "other", Name: "hidden", Kind: protocol.KindTable},
		{Schema: "public", Name: "user", Kind: protocol.KindTable},
		{Schema: "public", Name: "add1", Kind: protocol.KindFunction},
		{Schema: "public", Name: "add1", Kind: protocol.KindFunction}, // overload
		{Schema: "other", Name: "fx", Kind: protocol.KindFunction},
		{Schema: "app", Name: "do_it", Kind: protocol.KindProcedure},
	},
}

func pgComplete(src string) Result {
	return New(pgDialect, pgCatalog).Complete(src, len(src))
}

func TestPostgresQuoting(t *testing.T) {
	r := pgComplete("SELECT * FROM ")
	for _, want := range []string{`"Users"`, "orders", `"user"`, "other."} {
		if !has(r, want) {
			t.Errorf("missing %s in %v", want, values(r, ""))
		}
	}
	if has(r, "hidden") {
		t.Errorf("object outside the search path offered unqualified")
	}
	// A non-reserved keyword ("name") is a fine column name unquoted.
	r = New(pgDialect, pgCatalog).Complete(`SELECT  FROM "Users"`, len("SELECT "))
	if !has(r, "name") {
		t.Errorf("want unquoted name, got %v", values(r, TagColumns))
	}
	if got := values(pgComplete(`SELECT * FROM "U`), ""); !reflect.DeepEqual(got, []string{`"Users"`, `"user"`}) {
		t.Errorf(`"U: got %v`, got)
	}
}

func TestPostgresFunctionsAndCall(t *testing.T) {
	if got := values(pgComplete("SELECT ad"), TagFunctions); !reflect.DeepEqual(got, []string{"add1("}) {
		t.Errorf("functions: %v", got)
	}
	if got := values(pgComplete("CALL "), TagProcs); !reflect.DeepEqual(got, []string{"do_it"}) {
		t.Errorf("call: %v", got)
	}
	if got := values(pgComplete("CALL app."), TagProcs); !reflect.DeepEqual(got, []string{"do_it"}) {
		t.Errorf("call schema.: %v", got)
	}
}

func TestDollarQuoting(t *testing.T) {
	cases := map[string]bool{
		"SELECT $$;$$;":                    true,
		"SELECT $$;":                       false,
		"SELECT $f$ $$; $f$;":              true,
		"SELECT $f$ $$; $g$;":              false,
		"DO $$ BEGIN\nPERFORM 1;\nEND $$;": true,
		"SELECT $1;":                       true,
		"SELECT a$b;":                      true,
	}
	for src, want := range cases {
		if got := IsComplete(src, ""); got != want {
			t.Errorf("%q: got %v want %v", src, got, want)
		}
	}
	if r := pgComplete("SELECT $$ FROM "); len(r.Candidates) != 0 {
		t.Errorf("completed inside dollar quotes: %v", values(r, ""))
	}
}
