package output

import (
	"bytes"
	"encoding/json"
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
