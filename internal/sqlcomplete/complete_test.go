package sqlcomplete

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nojan1/dbc/internal/protocol"
)

var testDialect = Dialect{
	Keywords:       strings.Fields("SELECT FROM WHERE JOIN LEFT INNER ON AND OR AS ORDER BY GROUP INSERT INTO VALUES UPDATE SET DELETE USE EXEC TOP KEY TABLE"),
	Functions:      []string{"COUNT", "COALESCE"},
	Quote:          func(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" },
	BatchSeparator: "GO",
	DefaultSchemas: []string{"dbo"},
	SystemSchemas:  []string{"sys"},
	Lex:            Lex{Brackets: true},
}

func col(name, typ string) protocol.CatalogColumn {
	return protocol.CatalogColumn{Name: name, Type: typ}
}

var testCatalog = &protocol.Catalog{
	Database:      "Shop",
	DefaultSchema: "dbo",
	Databases:     []string{"master", "Shop"},
	Schemas:       []string{"dbo", "sales", "sys"},
	Objects: []protocol.Object{
		{Schema: "dbo", Name: "Customers", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
			col("CustomerId", "int"), col("Name", "nvarchar(100)"), col("Email", "nvarchar(200)")}},
		{Schema: "dbo", Name: "Orders", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
			col("OrderId", "int"), col("CustomerId", "int"), col("Total", "decimal(10,2)")}},
		{Schema: "dbo", Name: "Order Details", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
			col("Qty", "int"), col("Key", "int")}},
		{Schema: "dbo", Name: "ActiveCustomers", Kind: protocol.KindView, Columns: []protocol.CatalogColumn{
			col("CustomerId", "int")}},
		{Schema: "sales", Name: "Regions", Kind: protocol.KindTable, Columns: []protocol.CatalogColumn{
			col("RegionId", "int"), col("RegionName", "nvarchar(50)")}},
		{Schema: "dbo", Name: "usp_Report", Kind: protocol.KindProcedure},
		{Schema: "sys", Name: "tables", Kind: protocol.KindView, Columns: []protocol.CatalogColumn{
			col("name", "sysname"), col("object_id", "int")}},
	},
}

// complete runs the completer with the cursor at "|" (or the end).
func complete(src string) Result {
	cur := strings.Index(src, "|")
	if cur < 0 {
		cur = len(src)
	} else {
		src = src[:cur] + src[cur+1:]
	}
	return New(testDialect, testCatalog).Complete(src, cur)
}

func values(r Result, tag string) []string {
	var v []string
	for _, c := range r.Candidates {
		if tag == "" || c.Tag == tag {
			v = append(v, c.Value)
		}
	}
	return v
}

func has(r Result, val string) bool {
	for _, c := range r.Candidates {
		if c.Value == val {
			return true
		}
	}
	return false
}

func TestTablesAfterFrom(t *testing.T) {
	r := complete("SELECT * FROM ")
	got := values(r, TagTables)
	want := []string{"Customers", "Orders", "[Order Details]"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tables: got %v want %v", got, want)
	}
	if !has(r, "ActiveCustomers") || !has(r, "sales.") {
		t.Fatalf("expected view and schema: %v", values(r, ""))
	}
	if has(r, "tables") || has(r, "sys.") || has(r, "Regions") {
		t.Fatalf("system and non-default schema objects must not be offered unqualified: %v", values(r, ""))
	}
	if r.Prefix != "" {
		t.Fatalf("prefix %q", r.Prefix)
	}
}

func TestPartialTable(t *testing.T) {
	r := complete("select * from cu")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"Customers"}) {
		t.Fatalf("got %v", got)
	}
	if r.Prefix != "cu" {
		t.Fatalf("prefix %q", r.Prefix)
	}
	r = complete("SELECT * FROM [Ord")
	if got := values(r, TagTables); !reflect.DeepEqual(got, []string{"[Orders]", "[Order Details]"}) {
		t.Fatalf("bracketed: got %v", got)
	}
}

func TestSchemaQualified(t *testing.T) {
	r := complete("SELECT * FROM sales.")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"Regions"}) {
		t.Fatalf("got %v", got)
	}
	if got := values(complete("SELECT * FROM sys.ta"), ""); !reflect.DeepEqual(got, []string{"tables"}) {
		t.Fatalf("sys: got %v", got)
	}
}

func TestColumnsFromReferencedTables(t *testing.T) {
	r := complete("SELECT | FROM Customers")
	got := values(r, TagColumns)
	if !reflect.DeepEqual(got, []string{"CustomerId", "Name", "Email"}) {
		t.Fatalf("got %v", got)
	}
	if !has(r, "Customers.") || !has(r, "COUNT(") || !has(r, "FROM") {
		t.Fatalf("expected alias, function and keyword candidates: %v", values(r, ""))
	}
}

func TestColumnsAfterWhereWithJoin(t *testing.T) {
	r := complete("SELECT * FROM Customers c JOIN Orders o ON o.CustomerId = c.CustomerId WHERE to")
	if got := values(r, TagColumns); !reflect.DeepEqual(got, []string{"Total"}) {
		t.Fatalf("got %v", got)
	}
}

func TestAliasDot(t *testing.T) {
	r := complete("SELECT o.| FROM Customers AS c JOIN Orders o ON 1=1")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"OrderId", "CustomerId", "Total"}) {
		t.Fatalf("got %v", got)
	}
	r = complete("SELECT c.na| FROM Customers c")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"Name"}) || r.Prefix != "na" {
		t.Fatalf("got %v prefix %q", got, r.Prefix)
	}
}

func TestTableDotWithoutAlias(t *testing.T) {
	if got := values(complete("SELECT Orders.T| FROM Orders"), ""); !reflect.DeepEqual(got, []string{"Total"}) {
		t.Fatalf("got %v", got)
	}
	// Not referenced in the query, but known.
	if got := values(complete("SELECT dbo.Customers.E"), ""); !reflect.DeepEqual(got, []string{"Email"}) {
		t.Fatalf("got %v", got)
	}
	if got := values(complete("SELECT [Order Details].| FROM [Order Details]"), ""); !reflect.DeepEqual(got, []string{"Qty", "[Key]"}) {
		t.Fatalf("got %v", got)
	}
}

func TestCommaSeparatedFrom(t *testing.T) {
	r := complete("SELECT r.| FROM Customers c, sales.Regions r")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"RegionId", "RegionName"}) {
		t.Fatalf("got %v", got)
	}
	if got := values(complete("SELECT * FROM Customers c, Or"), TagTables); !reflect.DeepEqual(got, []string{"Orders", "[Order Details]"}) {
		t.Fatalf("after comma in FROM: got %v", got)
	}
}

func TestDuplicateColumnShownOnce(t *testing.T) {
	r := complete("SELECT Cust| FROM Customers c JOIN Orders o ON 1=1")
	if got := values(r, TagColumns); !reflect.DeepEqual(got, []string{"CustomerId"}) {
		t.Fatalf("got %v", got)
	}
	if d := r.Candidates[0].Description; !strings.Contains(d, "several") {
		t.Fatalf("description %q", d)
	}
}

func TestInsertColumns(t *testing.T) {
	r := complete("INSERT INTO Orders (OrderId, ")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"OrderId", "CustomerId", "Total"}) {
		t.Fatalf("got %v", got)
	}
}

func TestUpdateSet(t *testing.T) {
	r := complete("UPDATE Customers SET em")
	if got := values(r, TagColumns); !reflect.DeepEqual(got, []string{"Email"}) {
		t.Fatalf("got %v", got)
	}
	if got := values(complete("UPDATE "), TagTables); len(got) != 3 {
		t.Fatalf("tables after UPDATE: %v", got)
	}
}

func TestKeywordsAfterTableAndAtStart(t *testing.T) {
	r := complete("SELECT * FROM Customers c wh")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"where"}) {
		t.Fatalf("lowercase partial should give lowercase keyword: %v", got)
	}
	r = complete("SEL")
	if got := values(r, ""); !reflect.DeepEqual(got, []string{"SELECT"}) {
		t.Fatalf("got %v", got)
	}
}

func TestUseAndExec(t *testing.T) {
	if got := values(complete("USE "), ""); !reflect.DeepEqual(got, []string{"master", "Shop"}) {
		t.Fatalf("got %v", got)
	}
	if got := values(complete("EXEC usp"), ""); !reflect.DeepEqual(got, []string{"usp_Report"}) {
		t.Fatalf("got %v", got)
	}
}

func TestNoCompletionInStringsAndComments(t *testing.T) {
	for _, src := range []string{
		"SELECT * FROM Customers WHERE Name = 'Cu",
		"SELECT * FROM Customers WHERE Name = 'Cu|'",
		"SELECT * -- FROM Cu",
		"SELECT /* FROM Cu",
	} {
		if r := complete(src); len(r.Candidates) != 0 {
			t.Errorf("%q: unexpected %v", src, values(r, ""))
		}
	}
	// ... but right after a closed string or comment we do complete.
	if r := complete("SELECT /* x */ Cust| FROM Customers"); !has(r, "CustomerId") {
		t.Errorf("after comment: %v", values(r, ""))
	}
}

func TestMultipleStatements(t *testing.T) {
	src := "SELECT * FROM Orders;\nSELECT | FROM Customers;\nSELECT * FROM sales.Regions"
	r := complete(src)
	if has(r, "Total") || has(r, "RegionId") || !has(r, "Email") {
		t.Fatalf("columns must come from the current statement only: %v", values(r, TagColumns))
	}
	src = "SELECT * FROM Orders\nGO\nSELECT | FROM Customers"
	if r := complete(src); has(r, "Total") || !has(r, "Email") {
		t.Fatalf("GO separates statements: %v", values(r, TagColumns))
	}
}

func TestSubqueryParens(t *testing.T) {
	r := complete("SELECT * FROM Customers WHERE CustomerId IN (SELECT Cu| FROM Orders)")
	if !has(r, "CustomerId") {
		t.Fatalf("got %v", values(r, ""))
	}
}

func TestNoCatalog(t *testing.T) {
	r := New(testDialect, nil).Complete("SELECT * FROM Cu", 16)
	if len(r.Candidates) != 0 {
		t.Fatalf("got %v", values(r, ""))
	}
	r = New(testDialect, nil).Complete("sel", 3)
	if !has(r, "select") {
		t.Fatalf("keywords should work without a catalog: %v", values(r, ""))
	}
}

func TestLookup(t *testing.T) {
	c := New(testDialect, testCatalog)
	for name, want := range map[string]string{
		"customers":       "Customers",
		"dbo.Orders":      "Orders",
		"[Order Details]": "Order Details",
		"Regions":         "Regions", // unique outside the search path
		"sales.Regions":   "Regions",
	} {
		if o := c.Lookup(name); o == nil || o.Name != want {
			t.Errorf("%s: got %+v", name, o)
		}
	}
	if o := c.Lookup("nope"); o != nil {
		t.Errorf("unexpected %+v", o)
	}
}

func TestIsComplete(t *testing.T) {
	cases := map[string]bool{
		"":                          true,
		"SELECT 1":                  false,
		"SELECT 1;":                 true,
		"SELECT 1;  -- done":        true,
		"SELECT ';":                 false,
		"SELECT ';'":                false,
		"SELECT ';';":               true,
		"SELECT 1 /* ; ":            false,
		"SELECT 1\nGO":              true,
		"SELECT 1\n  go 3 ":         true,
		"SELECT 1\nGO x":            false,
		"SELECT 1 GO":               false,
		`\dt`:                       true,
		"CREATE PROC p AS SELECT 1": false,
	}
	for src, want := range cases {
		if got := IsComplete(src, "GO"); got != want {
			t.Errorf("%q: got %v want %v", src, got, want)
		}
	}
}

func TestTokenizeRoundTrip(t *testing.T) {
	src := "SELECT [a]]b], N'x''y', \"q\", @v, #t, 1.5 -- c\n/* b */ FROM t;"
	var b strings.Builder
	for _, tk := range Tokenize(src) {
		b.WriteString(tk.Text)
	}
	if b.String() != src {
		t.Fatalf("tokens do not cover input")
	}
	if got := Unquote("[a]]b]"); got != "a]b" {
		t.Fatalf("unquote: %q", got)
	}
}
