package output

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/nojan1/dbc/internal/protocol"
)

// FormatString is the prefix of the formatstring output format, which prints
// every row through a user template: "formatstring:{1} is {name}".
const FormatString = "formatstring"

const formatStringPrefix = FormatString + ":"

// IsFormatString reports whether format is a formatstring:TEMPLATE format.
func IsFormatString(format string) bool {
	return strings.HasPrefix(format, formatStringPrefix)
}

// fsPart is a literal piece of a template, or a placeholder when isRef.
type fsPart struct {
	isRef bool
	text  string // the literal, or the column name
	index int    // 1-based column number, 0 for a name reference
}

// parseFormatString parses a template. Placeholders are {N} (1-based column
// number) or {name} (column name); {{ and }} are literal braces; \n, \t and
// \\ are newline, tab and backslash.
func parseFormatString(tmpl string) ([]fsPart, error) {
	var parts []fsPart
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			parts = append(parts, fsPart{text: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(tmpl); i++ {
		c := tmpl[i]
		switch {
		case c == '\\' && i+1 < len(tmpl) && strings.IndexByte(`nt\`, tmpl[i+1]) >= 0:
			i++
			lit.WriteByte(map[byte]byte{'n': '\n', 't': '\t', '\\': '\\'}[tmpl[i]])
		case c == '{' && i+1 < len(tmpl) && tmpl[i+1] == '{',
			c == '}' && i+1 < len(tmpl) && tmpl[i+1] == '}':
			i++
			lit.WriteByte(c)
		case c == '}':
			return nil, fmt.Errorf("formatstring: unmatched } at position %d (write }} for a literal brace)", i+1)
		case c == '{':
			end := strings.IndexByte(tmpl[i+1:], '}')
			if end < 0 {
				return nil, fmt.Errorf("formatstring: unclosed { at position %d (write {{ for a literal brace)", i+1)
			}
			ref := tmpl[i+1 : i+1+end]
			if ref == "" {
				return nil, fmt.Errorf("formatstring: empty {} at position %d (use {1} or {column name})", i+1)
			}
			if strings.Contains(ref, "{") {
				return nil, fmt.Errorf("formatstring: { inside a placeholder at position %d", i+1)
			}
			p := fsPart{isRef: true, text: ref}
			if n, err := strconv.Atoi(ref); err == nil && strings.Trim(ref, "0123456789") == "" {
				if n < 1 {
					return nil, fmt.Errorf("formatstring: column numbers start at 1, got {%s}", ref)
				}
				p.index = n
			}
			flush()
			parts = append(parts, p)
			i += end + 1
		default:
			lit.WriteByte(c)
		}
	}
	flush()
	return parts, nil
}

func validateFormatString(format string) error {
	if format == FormatString {
		return fmt.Errorf(`formatstring needs a template, e.g. -o "formatstring:{1} has value {2}"`)
	}
	_, err := parseFormatString(strings.TrimPrefix(format, formatStringPrefix))
	return err
}

// resolveColumn finds the column a placeholder refers to: by number, by
// exact name, then by a unique case-insensitive name.
func resolveColumn(p fsPart, cols []protocol.Column) (int, error) {
	if p.index > 0 {
		if p.index > len(cols) {
			return 0, fmt.Errorf("formatstring: {%d} but the result has %d column(s)", p.index, len(cols))
		}
		return p.index - 1, nil
	}
	for i, c := range cols {
		if c.Name == p.text {
			return i, nil
		}
	}
	found := -1
	for i, c := range cols {
		if strings.EqualFold(c.Name, p.text) {
			if found >= 0 {
				return 0, fmt.Errorf("formatstring: {%s} matches several columns; use the exact case or a column number", p.text)
			}
			found = i
		}
	}
	if found < 0 {
		names := make([]string, len(cols))
		for i, c := range cols {
			names[i] = headerName(c)
		}
		return 0, fmt.Errorf("formatstring: no column named %q (columns: %s)", p.text, strings.Join(names, ", "))
	}
	return found, nil
}

// writeFormatString prints each row through the template, one line per row.
// Values are written as they are; NULL becomes an empty string.
func writeFormatString(w io.Writer, rs protocol.ResultSet, format string) error {
	parts, err := parseFormatString(strings.TrimPrefix(format, formatStringPrefix))
	if err != nil {
		return err
	}
	if len(rs.Columns) == 0 {
		return nil
	}
	cols := make([]int, len(parts))
	for i, p := range parts {
		if p.isRef {
			if cols[i], err = resolveColumn(p, rs.Columns); err != nil {
				return err
			}
		}
	}
	var buf strings.Builder
	for _, row := range rs.Rows {
		for i, p := range parts {
			if !p.isRef {
				buf.WriteString(p.text)
				continue
			}
			if c := cols[i]; c < len(row) && row[c] != nil {
				buf.WriteString(cell(row[c], noEscaper))
			}
		}
		buf.WriteByte('\n')
	}
	_, err = io.WriteString(w, buf.String())
	return err
}
