package saved

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// Target describes the database a query is rendered for.
type Target struct {
	Driver  string // "mssql", "postgres", "mysql", ...
	Dialect sqlcomplete.Dialect
}

type placeholder struct {
	name       string
	start, end int // byte range of ":name" in the body
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// placeholders finds ":name" outside strings, comments and quoted
// identifiers. "::name" (a PostgreSQL cast) is not a placeholder.
func placeholders(body string, lex sqlcomplete.Lex) []placeholder {
	toks := lex.Tokenize(body)
	var out []placeholder
	for k := 0; k+1 < len(toks); k++ {
		t, next := toks[k], toks[k+1]
		if !t.Is(':') || next.Kind != sqlcomplete.Word || next.Start != t.End || !identRe.MatchString(next.Text) {
			continue
		}
		if k > 0 && toks[k-1].Is(':') && toks[k-1].End == t.Start {
			continue
		}
		out = append(out, placeholder{name: next.Text, start: t.Start, end: next.End})
	}
	return out
}

// Check verifies that every :name in the query is declared. It returns
// warnings for declared parameters that are never used.
func (q *Query) Check(lex sqlcomplete.Lex) (warnings []string, err error) {
	used := map[string]bool{}
	var undeclared []string
	for _, ph := range placeholders(q.Body, lex) {
		if _, ok := q.Param(ph.name); !ok && !used[ph.name] {
			undeclared = append(undeclared, ":"+ph.name)
		}
		used[ph.name] = true
	}
	if len(undeclared) > 0 {
		return nil, fmt.Errorf("undeclared parameter %s (add a line like \"-- param: %s text\")",
			strings.Join(undeclared, ", "), undeclared[0][1:])
	}
	for _, p := range q.Params {
		if !used[p.Name] {
			warnings = append(warnings, fmt.Sprintf("parameter %s is declared but not used", p.Name))
		}
	}
	return warnings, nil
}

// Missing lists required parameters that args does not supply.
func (q *Query) Missing(args map[string]string) []Param {
	var out []Param
	for _, p := range q.Params {
		if _, ok := args[p.Name]; !ok && p.Required() {
			out = append(out, p)
		}
	}
	return out
}

// Render substitutes the parameters into the query body as literals of the
// target dialect. Values are validated against their declared types; text
// is quoted and escaped, identifiers are quoted. Optional parameters that
// are not given become NULL.
func (q *Query) Render(t Target, args map[string]string) (string, error) {
	if q.Driver != "" && t.Driver != "" && !strings.EqualFold(q.Driver, t.Driver) {
		return "", fmt.Errorf("query %s is written for %s, not %s", q.Name, q.Driver, t.Driver)
	}
	for k := range args {
		if _, ok := q.Param(k); !ok {
			return "", fmt.Errorf("query %s has no parameter %q%s", q.Name, k, paramList(q))
		}
	}
	if _, err := q.Check(t.Dialect.Lex); err != nil {
		return "", err
	}
	if missing := q.Missing(args); len(missing) > 0 {
		names := make([]string, len(missing))
		for i, p := range missing {
			names[i] = p.Name + "=" + strings.TrimSuffix(p.Type, "?")
		}
		return "", fmt.Errorf("missing parameter: %s", strings.Join(names, " "))
	}
	values := map[string]string{}
	for _, p := range q.Params {
		v, given := args[p.Name]
		if !given && p.Default != nil {
			v, given = *p.Default, true
		}
		if !given {
			values[p.Name] = "NULL"
			if strings.HasPrefix(p.Type, "list<") {
				values[p.Name] = "(NULL)"
			}
			continue
		}
		lit, err := literal(t, p.Type, v)
		if err != nil {
			return "", fmt.Errorf("parameter %s: %w", p.Name, err)
		}
		values[p.Name] = lit
	}
	var b strings.Builder
	last := 0
	for _, ph := range placeholders(q.Body, t.Dialect.Lex) {
		b.WriteString(q.Body[last:ph.start])
		b.WriteString(values[ph.name])
		last = ph.end
	}
	b.WriteString(q.Body[last:])
	return b.String(), nil
}

func paramList(q *Query) string {
	if len(q.Params) == 0 {
		return " (it takes none)"
	}
	names := make([]string, len(q.Params))
	for i, p := range q.Params {
		names[i] = p.Name
	}
	sort.Strings(names)
	return " (it has: " + strings.Join(names, ", ") + ")"
}

var numberRe = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

var timestampLayouts = []string{
	"2006-01-02",
	"2006-01-02 15:04", "2006-01-02T15:04",
	"2006-01-02 15:04:05", "2006-01-02T15:04:05",
	"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999",
	time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05.999999999Z07:00",
}

func literal(t Target, typ, v string) (string, error) {
	if inner, ok := strings.CutPrefix(typ, "list<"); ok {
		inner = strings.TrimSuffix(inner, ">")
		parts := strings.Split(v, ",")
		lits := make([]string, len(parts))
		for i, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				return "", fmt.Errorf("empty item in list %q", v)
			}
			lit, err := literal(t, inner, part)
			if err != nil {
				return "", err
			}
			lits[i] = lit
		}
		return "(" + strings.Join(lits, ", ") + ")", nil
	}
	switch typ {
	case "int":
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return "", fmt.Errorf("%q is not an integer", v)
		}
		return signed(strconv.FormatInt(n, 10)), nil
	case "number":
		s := strings.TrimPrefix(strings.TrimSpace(v), "+")
		if !numberRe.MatchString(s) {
			return "", fmt.Errorf("%q is not a number", v)
		}
		return signed(s), nil
	case "bool":
		var b bool
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "t", "yes", "y", "1", "on":
			b = true
		case "false", "f", "no", "n", "0", "off":
		default:
			return "", fmt.Errorf("%q is not a boolean (use true or false)", v)
		}
		if t.Driver == "postgres" {
			return strings.ToUpper(strconv.FormatBool(b)), nil
		}
		if b {
			return "1", nil
		}
		return "0", nil
	case "date":
		s := strings.TrimSpace(v)
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return "", fmt.Errorf("%q is not a date (use YYYY-MM-DD)", v)
		}
		return "'" + s + "'", nil
	case "timestamp":
		s := strings.TrimSpace(v)
		for _, layout := range timestampLayouts {
			if _, err := time.Parse(layout, s); err == nil {
				return "'" + s + "'", nil
			}
		}
		return "", fmt.Errorf("%q is not a timestamp (use YYYY-MM-DD hh:mm:ss)", v)
	case "text":
		return textLiteral(t.Driver, v)
	case "ident":
		quote := t.Dialect.Quote
		if quote == nil {
			quote = func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
		}
		parts := strings.Split(v, ".")
		for i, p := range parts {
			if p == "" {
				return "", fmt.Errorf("invalid name %q", v)
			}
			parts[i] = quote(p)
		}
		return strings.Join(parts, "."), nil
	case "raw":
		return v, nil
	}
	return "", fmt.Errorf("unknown type %q", typ)
}

// signed parenthesizes negative numbers so "x -:n" with n=-5 cannot turn
// into the comment "x --5".
func signed(s string) string {
	if strings.HasPrefix(s, "-") {
		return "(" + s + ")"
	}
	return s
}

// textLiteral quotes a string for the driver. Quotes are always doubled,
// which is correct whatever the server's backslash settings are; where
// backslashes are escape characters they are escaped too.
func textLiteral(driver, v string) (string, error) {
	if strings.ContainsRune(v, 0) {
		return "", fmt.Errorf("text contains a NUL character")
	}
	q := strings.ReplaceAll(v, "'", "''")
	switch driver {
	case "mssql":
		return "N'" + q + "'", nil
	case "postgres":
		if strings.Contains(v, `\`) {
			// E'' strings treat backslashes as escapes regardless of
			// standard_conforming_strings.
			return "E'" + strings.ReplaceAll(q, `\`, `\\`) + "'", nil
		}
		return "'" + q + "'", nil
	case "mysql":
		// Backslash escapes apply unless sql_mode has NO_BACKSLASH_ESCAPES;
		// even then, doubled quotes keep the value inside the literal.
		return "'" + strings.ReplaceAll(q, `\`, `\\`) + "'", nil
	}
	return "'" + q + "'", nil
}
