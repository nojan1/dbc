// Package saved stores named SQL queries as .sql files and renders their
// :name parameters as typed, escaped literals for a dialect.
//
// A saved query is a SQL file whose leading comment lines may hold settings:
//
//	-- description: Orders for a customer since a date
//	-- connection: prod
//	-- driver: mssql
//	-- param: customer int
//	-- param: since date = 2026-01-01
//	-- param: status text?
//	SELECT ... WHERE CustomerId = :customer AND Created >= :since ...
package saved

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/nojan1/dbc/internal/config"
)

// Query is a saved query.
type Query struct {
	Name        string
	Path        string
	Description string
	Connection  string // default connection
	Driver      string // database type the SQL is written for ("" = any)
	Params      []Param
	Text        string // the whole file
	Body        string // the file without its settings header
}

// Param is a declared parameter.
type Param struct {
	Name     string
	Type     string // int, number, text, date, timestamp, bool, ident, raw, list<...>
	Optional bool   // NULL when not given
	Default  *string
}

// Required reports whether a value must be supplied.
func (p Param) Required() bool { return !p.Optional && p.Default == nil }

// Spec renders the declaration, e.g. "since date = 2026-01-01".
func (p Param) Spec() string {
	s := p.Name + " " + p.Type
	if p.Optional {
		s += "?"
	}
	if p.Default != nil {
		s += " = " + *p.Default
	}
	return s
}

// Param looks up a declared parameter.
func (q *Query) Param(name string) (Param, bool) {
	for _, p := range q.Params {
		if p.Name == name {
			return p, true
		}
	}
	return Param{}, false
}

// Dir returns the directory holding saved queries: $DBC_QUERIES_DIR, or
// "queries" next to the configuration file.
func Dir() (string, error) {
	if d := os.Getenv("DBC_QUERIES_DIR"); d != "" {
		return d, nil
	}
	p, err := config.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "queries"), nil
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_][A-Za-z0-9_.-]*)*$`)

// ValidateName checks a query name ("report", "orders/by-customer").
func ValidateName(name string) error {
	if !nameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid query name %q: use letters, digits, '_', '-', '.', and '/' for folders", name)
	}
	return nil
}

// Path returns the file a saved query is (or would be) stored in.
func Path(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.FromSlash(name)+".sql"), nil
}

// ErrNotFound is returned by Load for unknown names.
var ErrNotFound = errors.New("no such saved query")

// Load reads and parses a saved query.
func Load(name string) (*Query, error) {
	p, err := Path(name)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w %q (see 'dbc saved list')", ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	q, err := Parse(name, string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	q.Path = p
	return q, nil
}

// Exists reports whether a saved query exists.
func Exists(name string) bool {
	p, err := Path(name)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// List returns all saved queries sorted by name. Files that fail to parse
// are returned with only Name, Path and Description (holding the error)
// set, so they can still be listed and fixed.
func List() ([]*Query, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	var out []*Query
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && p == dir {
				return filepath.SkipDir
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".sql") {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		name := strings.TrimSuffix(filepath.ToSlash(rel), ".sql")
		if ValidateName(name) != nil {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		q, perr := Parse(name, string(b))
		if perr != nil {
			q = &Query{Name: name, Description: "(error: " + perr.Error() + ")"}
		}
		q.Path = p
		out = append(out, q)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

// Save validates and writes a saved query, creating folders as needed.
func Save(name, text string) (*Query, error) {
	q, err := Parse(name, text)
	if err != nil {
		return nil, err
	}
	p, err := Path(name)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		return nil, err
	}
	q.Path = p
	return q, nil
}

// Remove deletes a saved query (and folders left empty).
func Remove(name string) error {
	p, err := Path(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w %q", ErrNotFound, name)
		}
		return err
	}
	dir, _ := Dir()
	for d := filepath.Dir(p); d != dir && strings.HasPrefix(d, dir); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			break
		}
	}
	return nil
}

var (
	headerRe = regexp.MustCompile(`^--\s*([A-Za-z_]+)\s*:\s*(.*?)\s*$`)
	paramRe  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s+(list<\s*[a-z]+\s*>|[a-z]+)(\?)?(?:\s*=\s*(.*))?$`)
)

var scalarTypes = map[string]bool{
	"int": true, "number": true, "text": true, "date": true, "timestamp": true,
	"bool": true, "ident": true, "raw": true,
}

var listTypes = map[string]bool{"int": true, "number": true, "text": true, "date": true}

// Parse reads the settings header of a saved query. The header is the run
// of "-- key: value" comment lines at the top; other comments end it.
func Parse(name, text string) (*Query, error) {
	q := &Query{Name: name, Text: text}
	lines := strings.SplitAfter(text, "\n")
	i := 0
	for ; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		m := headerRe.FindStringSubmatch(line)
		if m == nil || !knownKey(strings.ToLower(m[1])) {
			break // first line of the SQL (or an ordinary comment)
		}
		switch val := m[2]; strings.ToLower(m[1]) {
		case "description":
			q.Description = val
		case "connection":
			q.Connection = val
		case "driver":
			q.Driver = val
		case "param":
			p, err := parseParam(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
			if _, dup := q.Param(p.Name); dup {
				return nil, fmt.Errorf("line %d: parameter %q declared twice", i+1, p.Name)
			}
			q.Params = append(q.Params, p)
		}
	}
	q.Body = strings.Join(lines[i:], "")
	if strings.TrimSpace(q.Body) == "" {
		return nil, errors.New("no SQL after the settings")
	}
	return q, nil
}

func knownKey(k string) bool {
	switch k {
	case "description", "connection", "driver", "param":
		return true
	}
	return false
}

func parseParam(s string) (Param, error) {
	m := paramRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Param{}, fmt.Errorf("invalid param %q, expected: NAME TYPE[?] [= DEFAULT]", s)
	}
	p := Param{Name: m[1], Type: strings.ReplaceAll(m[2], " ", ""), Optional: m[3] == "?"}
	if inner, ok := strings.CutPrefix(p.Type, "list<"); ok {
		inner = strings.TrimSuffix(inner, ">")
		if !listTypes[inner] {
			return Param{}, fmt.Errorf("param %s: unsupported list type %q (use list<int>, list<number>, list<text> or list<date>)", p.Name, p.Type)
		}
	} else if !scalarTypes[p.Type] {
		return Param{}, fmt.Errorf("param %s: unknown type %q (use int, number, text, date, timestamp, bool, ident, raw or list<...>)", p.Name, p.Type)
	}
	if m[4] != "" || strings.Contains(s, "=") {
		d := m[4]
		p.Default = &d
	}
	return p, nil
}
