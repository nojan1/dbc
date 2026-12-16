package output

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nojan1/dbc/internal/protocol"
)

var sample = protocol.ResultSet{
	Columns: []protocol.Column{{Name: "id"}, {Name: "name"}, {Name: ""}, {Name: "name"}},
	Rows: [][]any{
		{json.Number("1"), "alice", nil, "a\tb"},
		{json.Number("22"), "日本", true, "x<y>&\"z\"\nnext"},
	},
}

func render(t *testing.T, opts Options) string {
	t.Helper()
	var b bytes.Buffer
	if err := Write(&b, []protocol.ResultSet{sample}, opts); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestTable(t *testing.T) {
	got := render(t, Options{Format: Table})
	want := `+----+-------+------------------+----------------+
| id | name  | (no column name) | name           |
+----+-------+------------------+----------------+
|  1 | alice | NULL             | a\tb           |
| 22 | 日本  | true             | x<y>&"z"\nnext |
+----+-------+------------------+----------------+
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestTableTruncate(t *testing.T) {
	got := render(t, Options{Format: Table, MaxWidth: 4, NoHeader: true})
	want := `+----+------+------+------+
|  1 | ali… | NULL | a\tb |
| 22 | 日本 | true | x<y… |
+----+------+------+------+
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestPlain(t *testing.T) {
	got := render(t, Options{Format: Plain})
	want := "id\tname\t\tname\n1\talice\tNULL\ta\\tb\n22\t日本\ttrue\tx<y>&\"z\"\\nnext\n"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestJSON(t *testing.T) {
	got := render(t, Options{Format: JSON})
	want := `[
  {"id": 1, "name": "alice", "column3": null, "name_2": "a\tb"},
  {"id": 22, "name": "日本", "column3": true, "name_2": "x<y>&\"z\"\nnext"}
]
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	var v []map[string]any
	if err := json.Unmarshal([]byte(got), &v); err != nil {
		t.Fatal(err)
	}
}

func TestJSONEmpty(t *testing.T) {
	var b bytes.Buffer
	_ = Write(&b, []protocol.ResultSet{{Columns: []protocol.Column{{Name: "a"}}}}, Options{Format: JSON})
	if b.String() != "[]\n" {
		t.Fatalf("got %q", b.String())
	}
}

func TestTableAlignment(t *testing.T) {
	var b bytes.Buffer
	rs := protocol.ResultSet{
		Columns: []protocol.Column{{Name: "n"}, {Name: "nulls"}, {Name: "path"}},
		Rows: [][]any{
			{json.Number("5"), nil, `C:\x`},
			{nil, nil, "y"},
			{json.Number("100"), nil, "z"},
		},
	}
	_ = Write(&b, []protocol.ResultSet{rs}, Options{Format: Table})
	want := `+------+-------+------+
| n    | nulls | path |
+------+-------+------+
|    5 | NULL  | C:\x |
| NULL | NULL  | y    |
|  100 | NULL  | z    |
+------+-------+------+
`
	if b.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestCSV(t *testing.T) {
	rs := protocol.ResultSet{
		Columns: []protocol.Column{{Name: "id"}, {Name: "name, full"}, {Name: "note"}, {Name: "ok"}, {Name: "amount"}},
		Rows: [][]any{
			{json.Number("1"), `O"Brien`, "line1\nline2", true, json.Number("1.50")},
			{json.Number("2"), "", nil, false, nil},
			{json.Number("3"), " padded ", "a,b", nil, json.Number("-3")},
		},
	}
	var b strings.Builder
	if err := Write(&b, []protocol.ResultSet{rs, {Columns: []protocol.Column{{Name: "n"}}, Rows: [][]any{{json.Number("7")}}}}, Options{Format: CSV}); err != nil {
		t.Fatal(err)
	}
	want := "id,\"name, full\",note,ok,amount\n" +
		"1,\"O\"\"Brien\",\"line1\nline2\",true,1.50\n" +
		"2,\"\",,false,\n" +
		"3,\" padded \",\"a,b\",,-3\n" +
		"\n" +
		"n\n7\n"
	if b.String() != want {
		t.Errorf("got\n%q\nwant\n%q", b.String(), want)
	}
	// Parsable by a standard CSV reader, with NULL and "" kept apart.
	recs, err := csv.NewReader(strings.NewReader(strings.SplitN(b.String(), "\n\n", 2)[0])).ReadAll()
	if err != nil || len(recs) != 4 || recs[1][2] != "line1\nline2" || recs[1][1] != `O"Brien` {
		t.Errorf("csv reader: %v %q", err, recs)
	}
	b.Reset()
	Write(&b, []protocol.ResultSet{rs}, Options{Format: CSV, NoHeader: true})
	if strings.HasPrefix(b.String(), "id,") {
		t.Error("header not dropped")
	}
}

func TestFormatString(t *testing.T) {
	rs := protocol.ResultSet{
		Columns: []protocol.Column{{Name: "Id"}, {Name: "Customer Name"}, {Name: "note"}},
		Rows: [][]any{
			{json.Number("1"), "Ada", nil},
			{json.Number("2"), "Bob\tby", "x"},
		},
	}
	cases := []struct{ tmpl, want string }{
		{"{1}: {2}", "1: Ada\n2: Bob\tby\n"},
		{"{Customer Name} ({id})", "Ada (1)\nBob\tby (2)\n"},
		{"[{note}]", "[]\n[x]\n"},
		{`{{{1}}}\t{{}}\n`, "{1}\t{}\n\n{2}\t{}\n\n"},
		{`C:\dir\{1}`, "C:\\dir\\1\nC:\\dir\\2\n"},
		{"no placeholders", "no placeholders\nno placeholders\n"},
	}
	for _, c := range cases {
		format := "formatstring:" + c.tmpl
		if err := Validate(format); err != nil {
			t.Fatalf("%q: %v", c.tmpl, err)
		}
		var b bytes.Buffer
		if err := Write(&b, []protocol.ResultSet{rs, rs}, Options{Format: format}); err != nil {
			t.Fatalf("%q: %v", c.tmpl, err)
		}
		if got := b.String(); got != c.want+c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.tmpl, got, c.want+c.want)
		}
	}
}

func TestFormatStringErrors(t *testing.T) {
	for _, f := range []string{"formatstring", "formatstring:{1", "formatstring:1}", "formatstring:{}", "formatstring:{0}", "formatstring:{a{b}"} {
		if err := Validate(f); err == nil {
			t.Errorf("Validate(%q): expected an error", f)
		}
	}
	rs := protocol.ResultSet{Columns: []protocol.Column{{Name: "a"}, {Name: "A"}}, Rows: [][]any{{"x", "y"}}}
	for tmpl, want := range map[string]string{
		"{3}":    "has 2 column(s)",
		"{b}":    `no column named "b"`,
		"{A}{a}": "",
		"{a}{A}": "",
	} {
		var b bytes.Buffer
		err := Write(&b, []protocol.ResultSet{rs}, Options{Format: "formatstring:" + tmpl})
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", tmpl, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: got %v, want error containing %q", tmpl, err, want)
		}
	}
	// Ambiguous case-insensitive match.
	rs.Columns = []protocol.Column{{Name: "Ab"}, {Name: "aB"}}
	if err := Write(&bytes.Buffer{}, []protocol.ResultSet{rs}, Options{Format: "formatstring:{ab}"}); err == nil || !strings.Contains(err.Error(), "several") {
		t.Errorf("ambiguous: got %v", err)
	}
}
