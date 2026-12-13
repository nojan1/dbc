// Package sqlcomplete provides a forgiving SQL tokenizer and context-aware
// completion of keywords, tables, columns and other catalog objects.
//
// It is not a SQL parser: it only looks at the tokens around the cursor and
// the FROM/JOIN/... clauses of the statement being edited, which is enough
// for completion and works on incomplete input.
package sqlcomplete

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// TokenKind classifies tokens.
type TokenKind int

const (
	Word    TokenKind = iota // identifier or keyword (incl. @var, #temp)
	Quoted                   // [ident], "ident" or `ident`
	String                   // 'text' (also the text part of N'text')
	Number                   // 123, 1.5
	Comment                  // -- line or /* block */
	Punct                    // any other single character
	Space                    // whitespace
)

// Token is a lexical token. Start and End are byte offsets into the input.
type Token struct {
	Kind         TokenKind
	Start, End   int
	Text         string
	Unterminated bool // string, quoted identifier or block comment without its closing delimiter
}

// Upper returns the uppercased text of a Word token, or "" for other kinds.
func (t Token) Upper() string {
	if t.Kind != Word {
		return ""
	}
	return strings.ToUpper(t.Text)
}

// Is reports whether t is a Punct token with the given character.
func (t Token) Is(c byte) bool {
	return t.Kind == Punct && len(t.Text) == 1 && t.Text[0] == c
}

// IsIdent reports whether t can be an identifier (word or quoted).
func (t Token) IsIdent() bool { return t.Kind == Word || t.Kind == Quoted }

// Ident returns the identifier with quotes removed.
func (t Token) Ident() string {
	if t.Kind != Quoted {
		return t.Text
	}
	return Unquote(t.Text)
}

// Unquote strips [..], ".." or `..` quoting (tolerating a missing closer).
func Unquote(s string) string {
	if s == "" {
		return s
	}
	var closer string
	switch s[0] {
	case '[':
		closer = "]"
	case '"':
		closer = `"`
	case '`':
		closer = "`"
	default:
		return s
	}
	s = s[1:]
	if strings.HasSuffix(s, closer) {
		s = s[:len(s)-1]
	}
	return strings.ReplaceAll(s, closer+closer, closer)
}

func isWordStart(r rune) bool {
	return r == '_' || r == '@' || r == '#' || unicode.IsLetter(r)
}

func isWordChar(r rune) bool {
	return isWordStart(r) || r == '$' || unicode.IsDigit(r)
}

// Tokenize splits src into tokens. It never fails; unterminated constructs
// extend to the end of input and are flagged.
func Tokenize(src string) []Token {
	var toks []Token
	i := 0
	emit := func(kind TokenKind, end int, unterminated bool) {
		toks = append(toks, Token{Kind: kind, Start: i, End: end, Text: src[i:end], Unterminated: unterminated})
		i = end
	}
	for i < len(src) {
		r, size := utf8.DecodeRuneInString(src[i:])
		switch {
		case unicode.IsSpace(r):
			j := i + size
			for j < len(src) {
				r2, s2 := utf8.DecodeRuneInString(src[j:])
				if !unicode.IsSpace(r2) {
					break
				}
				j += s2
			}
			emit(Space, j, false)
		case r == '-' && strings.HasPrefix(src[i:], "--"):
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				emit(Comment, len(src), false)
			} else {
				emit(Comment, i+j, false)
			}
		case r == '/' && strings.HasPrefix(src[i:], "/*"):
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				emit(Comment, len(src), true)
			} else {
				emit(Comment, i+2+j+2, false)
			}
		case r == '\'':
			end, ok := scanQuoted(src, i, '\'')
			emit(String, end, !ok)
		case r == '[':
			end, ok := scanQuoted(src, i, ']')
			emit(Quoted, end, !ok)
		case r == '"':
			end, ok := scanQuoted(src, i, '"')
			emit(Quoted, end, !ok)
		case r == '`':
			end, ok := scanQuoted(src, i, '`')
			emit(Quoted, end, !ok)
		case r == '$' && dollarTag(src[i:]) != "":
			// PostgreSQL dollar quoting: $$...$$ or $tag$...$tag$
			tag := dollarTag(src[i:])
			j := strings.Index(src[i+len(tag):], tag)
			if j < 0 {
				emit(String, len(src), true)
			} else {
				emit(String, i+len(tag)+j+len(tag), false)
			}
		case unicode.IsDigit(r):
			j := i + size
			for j < len(src) && (src[j] >= '0' && src[j] <= '9' || src[j] == '.') {
				j++
			}
			emit(Number, j, false)
		case isWordStart(r):
			j := i + size
			for j < len(src) {
				r2, s2 := utf8.DecodeRuneInString(src[j:])
				if !isWordChar(r2) {
					break
				}
				j += s2
			}
			emit(Word, j, false)
		default:
			emit(Punct, i+size, false)
		}
	}
	return toks
}

// scanQuoted returns the end offset of a quoted run starting at src[start]
// and closed by closer (doubled closers are escapes).
func scanQuoted(src string, start int, closer byte) (int, bool) {
	j := start + 1
	for j < len(src) {
		if src[j] == closer {
			if j+1 < len(src) && src[j+1] == closer {
				j += 2
				continue
			}
			return j + 1, true
		}
		j++
	}
	return len(src), false
}

// IsComplete reports whether an interactive input buffer forms a complete
// command: it ends with ';' (outside strings and comments), its last line is
// a batch separator such as GO (if sep is non-empty), or it is a meta command
// starting with a backslash.
func IsComplete(src, sep string) bool {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" || strings.HasPrefix(trimmed, `\`) {
		return true
	}
	if sep != "" {
		lines := strings.Split(trimmed, "\n")
		if IsSeparatorLine(lines[len(lines)-1], sep) {
			return true
		}
	}
	toks := Tokenize(src)
	for i := len(toks) - 1; i >= 0; i-- {
		t := toks[i]
		if t.Unterminated {
			return false
		}
		if t.Kind == Space || t.Kind == Comment {
			continue
		}
		return t.Is(';')
	}
	return false
}

// IsSeparatorLine reports whether line is a batch separator ("GO", "GO 5").
func IsSeparatorLine(line, sep string) bool {
	f := strings.Fields(line)
	if len(f) == 0 || len(f) > 2 || !strings.EqualFold(f[0], sep) {
		return false
	}
	if len(f) == 2 {
		for _, c := range f[1] {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

// dollarTag returns the opening "$tag$" at the start of s, or "".
func dollarTag(s string) string {
	for j := 1; j < len(s); j++ {
		c := s[j]
		switch {
		case c == '$':
			return s[:j+1]
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80:
		case c >= '0' && c <= '9' && j > 1:
		default:
			return ""
		}
	}
	return ""
}
