// Package catalog renders catalog listings shared by the CLI and the REPL.
package catalog

import (
	"fmt"
	"path"
	"strings"

	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// Objects lists tables and views (or, with routines, procedures and
// functions) matching pattern. System schemas are only included when the
// pattern is non-empty or system is set.
func Objects(cat *protocol.Catalog, d sqlcomplete.Dialect, pattern string, routines, system bool) protocol.ResultSet {
	kinds := map[string]bool{protocol.KindTable: true, protocol.KindView: true}
	if routines {
		kinds = map[string]bool{protocol.KindProcedure: true, protocol.KindFunction: true, protocol.KindTableFunction: true}
	}
	sys := map[string]bool{}
	for _, s := range d.SystemSchemas {
		sys[strings.ToLower(s)] = true
	}
	rs := protocol.ResultSet{Columns: cols("schema", "name", "kind"), Rows: [][]any{}}
	for _, o := range cat.Objects {
		if !kinds[o.Kind] || (pattern == "" && !system && sys[strings.ToLower(o.Schema)]) || !Match(pattern, o) {
			continue
		}
		rs.Rows = append(rs.Rows, []any{o.Schema, o.Name, o.Kind})
	}
	return rs
}

// Describe returns a title line and the columns of a table or view.
func Describe(cat *protocol.Catalog, d sqlcomplete.Dialect, name string) (string, protocol.ResultSet, error) {
	o := sqlcomplete.New(d, cat).Lookup(name)
	if o == nil {
		return "", protocol.ResultSet{}, fmt.Errorf("no table or view named %q in %s", name, cat.Database)
	}
	title := strings.ToUpper(o.Kind[:1]) + o.Kind[1:] + " " + QualifiedName(o)
	rs := protocol.ResultSet{Columns: cols("column", "type", "nullable"), Rows: [][]any{}}
	for _, c := range o.Columns {
		rs.Rows = append(rs.Rows, []any{c.Name, c.Type, c.Nullable})
	}
	return title, rs, nil
}

// Match reports whether an object matches a pattern: with * ? or [ it is a
// glob on "name" or "schema.name", otherwise a substring of "schema.name".
// Matching is case-insensitive; an empty pattern matches everything.
func Match(pattern string, o protocol.Object) bool {
	if pattern == "" {
		return true
	}
	p := strings.ToLower(pattern)
	name := strings.ToLower(o.Name)
	full := strings.ToLower(o.Schema + "." + o.Name)
	if strings.ContainsAny(p, "*?[") {
		m1, _ := path.Match(p, name)
		m2, _ := path.Match(p, full)
		return m1 || m2
	}
	return strings.Contains(full, p)
}

// QualifiedName returns schema.name.
func QualifiedName(o *protocol.Object) string {
	if o.Schema == "" {
		return o.Name
	}
	return o.Schema + "." + o.Name
}

func cols(names ...string) []protocol.Column {
	c := make([]protocol.Column, len(names))
	for i, n := range names {
		c[i] = protocol.Column{Name: n}
	}
	return c
}
