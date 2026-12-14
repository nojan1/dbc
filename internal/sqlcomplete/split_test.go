package sqlcomplete

import (
	"reflect"
	"testing"
)

var mysqlLike = Dialect{
	Lex:              Lex{DoubleQuoteStrings: true, BackslashEscapes: true, HashComments: true},
	DelimiterCommand: true,
}

func TestLexRules(t *testing.T) {
	kinds := func(l Lex, src string) []TokenKind {
		var k []TokenKind
		for _, t := range l.Tokenize(src) {
			if t.Kind != Space {
				k = append(k, t.Kind)
			}
		}
		return k
	}
	cases := []struct {
		lex  Lex
		src  string
		want []TokenKind
	}{
		{mysqlLike.Lex, `'it\'s'`, []TokenKind{String}},
		{Permissive, `'it\'s'`, []TokenKind{String, Word, String}},
		{mysqlLike.Lex, `"a;b"`, []TokenKind{String}},
		{Permissive, `"a;b"`, []TokenKind{Quoted}},
		{mysqlLike.Lex, "# x;\n1", []TokenKind{Comment, Number}},
		{Permissive, "#tmp", []TokenKind{Word}},
		{Lex{}, "a[1]", []TokenKind{Word, Punct, Number, Punct}},
		{Lex{}, "$$x$$", []TokenKind{Punct, Punct, Word}},
	}
	for _, tc := range cases {
		if got := kinds(tc.lex, tc.src); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%+v %q: got %v want %v", tc.lex, tc.src, got, tc.want)
		}
	}
}

func TestSplitDelimiter(t *testing.T) {
	src := "SELECT 'a;b'; -- c;\n" +
		"DELIMITER //\n" +
		"CREATE PROCEDURE p()\nBEGIN\n  SELECT 1;\n  SELECT 2;\nEND//\n" +
		"CALL p() //\n" +
		"delimiter $$\n" +
		"SELECT 3$$ SELECT 4$$\n" +
		"DELIMITER ;\n" +
		";; SELECT \"x;\"; # y;\n" +
		"SELECT 5"
	stmts, rest, final := mysqlLike.Split(src, "")
	want := []string{
		"SELECT 'a;b'",
		"CREATE PROCEDURE p()\nBEGIN\n  SELECT 1;\n  SELECT 2;\nEND",
		"CALL p()",
		"SELECT 3",
		"SELECT 4",
		`SELECT "x;"`,
	}
	if !reflect.DeepEqual(stmts, want) || rest != "# y;\nSELECT 5" || final != ";" {
		t.Errorf("got %q rest %q final %q", stmts, rest, final)
	}
}

func TestSplitNoDelimiterCommand(t *testing.T) {
	// Without DELIMITER support the word is ordinary SQL.
	d := Dialect{Lex: Permissive}
	stmts, rest, _ := d.Split("DELIMITER //\nSELECT 1; SELECT 2", ";")
	if !reflect.DeepEqual(stmts, []string{"DELIMITER //\nSELECT 1"}) || rest != "SELECT 2" {
		t.Errorf("got %q %q", stmts, rest)
	}
}

func TestIsCompleteMySQL(t *testing.T) {
	cases := []struct {
		src, delim string
		want       bool
	}{
		{"DELIMITER //", ";", true},
		{"SELECT 1;", "//", false},
		{"SELECT 1//", "//", true},
		{"SELECT 1// -- done", "//", true},
		{"CREATE PROCEDURE p() BEGIN SELECT 1;", "//", false},
		{"SELECT 'it\\'s;", ";", false},
		{"SELECT 'it\\'s';", ";", true},
		{"SELECT 1 # ;", ";", false},
		{"SELECT 1; # done", ";", true},
		{"DELIMITER //\nSELECT 1;", ";", false},
	}
	for _, tc := range cases {
		if got := mysqlLike.IsComplete(tc.src, tc.delim); got != tc.want {
			t.Errorf("%q (delim %q): got %v want %v", tc.src, tc.delim, got, tc.want)
		}
	}
}
