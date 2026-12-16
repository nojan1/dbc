// Package output renders result sets as table, plain (TSV), CSV, JSON or
// through a user template (formatstring:...).
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/mattn/go-runewidth"

	"github.com/nojan1/dbc/internal/protocol"
)

// Formats
const (
	Table = "table"
	Plain = "plain"
	JSON  = "json"
	CSV   = "csv"
)

// Formats lists the supported formats.
var Formats = []string{Table, Plain, CSV, JSON}

// Options tweak rendering.
type Options struct {
	Format   string
	NoHeader bool
	// MaxWidth truncates table cells wider than this (0 = unlimited).
	MaxWidth int
}

// Validate checks the format name, and the template of a formatstring.
func Validate(format string) error {
	if format == FormatString || IsFormatString(format) {
		return validateFormatString(format)
	}
	for _, f := range Formats {
		if f == format {
			return nil
		}
	}
	return fmt.Errorf("unknown output format %q (use %s or formatstring:TEMPLATE)", format, strings.Join(Formats, ", "))
}

// Write renders all result sets to w. Multiple sets are separated by a blank
// line (table, plain, csv), emitted as consecutive JSON documents (json) or
// simply follow each other (formatstring).
func Write(w io.Writer, sets []protocol.ResultSet, opts Options) error {
	for i, rs := range sets {
		if err := WriteOne(w, rs, i == 0, opts); err != nil {
			return err
		}
	}
	return nil
}

// WriteOne renders a single set, e.g. for interleaving with messages.
func WriteOne(w io.Writer, rs protocol.ResultSet, first bool, opts Options) error {
	if IsFormatString(opts.Format) {
		return writeFormatString(w, rs, opts.Format)
	}
	if !first && opts.Format != JSON {
		fmt.Fprintln(w)
	}
	switch opts.Format {
	case Plain:
		return writePlain(w, rs, opts)
	case CSV:
		return writeCSV(w, rs, opts)
	case JSON:
		return writeJSON(w, rs)
	default:
		return writeTable(w, rs, opts)
	}
}

// cell renders a value as a single line of text using esc.
func cell(v any, esc *strings.Replacer) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return esc.Replace(x)
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	default:
		return esc.Replace(fmt.Sprint(x))
	}
}

// plainEscaper keeps TSV output unambiguous for scripts.
var plainEscaper = strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\r", "\\r", "\t", "\\t")

// tableEscaper only keeps each row on one line; backslashes stay readable.
var tableEscaper = strings.NewReplacer("\n", "\\n", "\r", "\\r", "\t", "\\t")

func isNumeric(v any) bool {
	_, ok := v.(json.Number)
	return ok
}

func headerName(c protocol.Column) string {
	if c.Name == "" {
		return "(no column name)"
	}
	return c.Name
}

func writeTable(w io.Writer, rs protocol.ResultSet, opts Options) error {
	n := len(rs.Columns)
	if n == 0 {
		return nil
	}
	widths := make([]int, n)
	header := make([]string, n)
	for i, c := range rs.Columns {
		header[i] = truncate(headerName(c), opts.MaxWidth)
		widths[i] = runewidth.StringWidth(header[i])
	}
	cells := make([][]string, len(rs.Rows))
	// Right-align columns whose non-NULL values are all numbers.
	numeric := make([]int, n)
	other := make([]int, n)
	for r, row := range rs.Rows {
		cells[r] = make([]string, n)
		for i := 0; i < n && i < len(row); i++ {
			s := truncate(cell(row[i], tableEscaper), opts.MaxWidth)
			cells[r][i] = s
			if sw := runewidth.StringWidth(s); sw > widths[i] {
				widths[i] = sw
			}
			switch {
			case isNumeric(row[i]):
				numeric[i]++
			case row[i] != nil:
				other[i]++
			}
		}
	}
	rightAlign := make([]bool, n)
	for i := range rightAlign {
		rightAlign[i] = numeric[i] > 0 && other[i] == 0
	}

	var buf bytes.Buffer
	sep := func() {
		buf.WriteByte('+')
		for _, wd := range widths {
			buf.WriteString(strings.Repeat("-", wd+2))
			buf.WriteByte('+')
		}
		buf.WriteByte('\n')
	}
	line := func(vals []string, align []bool) {
		buf.WriteByte('|')
		for i, v := range vals {
			pad := strings.Repeat(" ", widths[i]-runewidth.StringWidth(v))
			buf.WriteByte(' ')
			if align != nil && align[i] {
				buf.WriteString(pad + v)
			} else {
				buf.WriteString(v + pad)
			}
			buf.WriteString(" |")
		}
		buf.WriteByte('\n')
	}
	sep()
	if !opts.NoHeader {
		line(header, nil)
		sep()
	}
	for _, row := range cells {
		line(row, rightAlign)
	}
	if len(cells) > 0 {
		sep()
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func truncate(s string, max int) string {
	if max <= 0 || runewidth.StringWidth(s) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return runewidth.Truncate(s, max, "…")
}

func writePlain(w io.Writer, rs protocol.ResultSet, opts Options) error {
	var buf bytes.Buffer
	if !opts.NoHeader {
		for i, c := range rs.Columns {
			if i > 0 {
				buf.WriteByte('\t')
			}
			buf.WriteString(plainEscaper.Replace(c.Name))
		}
		buf.WriteByte('\n')
	}
	for _, row := range rs.Rows {
		for i, v := range row {
			if i > 0 {
				buf.WriteByte('\t')
			}
			buf.WriteString(cell(v, plainEscaper))
		}
		buf.WriteByte('\n')
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// writeCSV writes RFC 4180 CSV with LF line endings. As in PostgreSQL's
// COPY ... CSV, NULL is an empty field and an empty string is "", so the two
// stay distinguishable.
func writeCSV(w io.Writer, rs protocol.ResultSet, opts Options) error {
	var buf bytes.Buffer
	if !opts.NoHeader {
		for i, c := range rs.Columns {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.WriteString(csvField(c.Name, true))
		}
		buf.WriteByte('\n')
	}
	for _, row := range rs.Rows {
		for i, v := range row {
			if i > 0 {
				buf.WriteByte(',')
			}
			switch x := v.(type) {
			case nil:
			case string:
				buf.WriteString(csvField(x, true))
			default:
				buf.WriteString(csvField(cell(x, noEscaper), false))
			}
		}
		buf.WriteByte('\n')
	}
	_, err := w.Write(buf.Bytes())
	return err
}

var noEscaper = strings.NewReplacer()

// csvField quotes s if needed; quoteEmpty marks an empty string as "".
func csvField(s string, quoteEmpty bool) string {
	if s == "" {
		if quoteEmpty {
			return `""`
		}
		return ""
	}
	if strings.ContainsAny(s, ",\"\r\n") || s[0] == ' ' || s[len(s)-1] == ' ' {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// jsonKeys makes column names usable as unique object keys.
func jsonKeys(cols []protocol.Column) []string {
	keys := make([]string, len(cols))
	seen := map[string]int{}
	for i, c := range cols {
		k := c.Name
		if k == "" {
			k = "column" + strconv.Itoa(i+1)
		}
		if n := seen[k]; n > 0 {
			seen[k] = n + 1
			k = k + "_" + strconv.Itoa(n+1)
		} else {
			seen[k] = 1
		}
		keys[i] = k
	}
	return keys
}

// writeJSON emits the set as an array of objects whose keys keep the column
// order.
func writeJSON(w io.Writer, rs protocol.ResultSet) error {
	keys := jsonKeys(rs.Columns)
	encKeys := make([][]byte, len(keys))
	for i, k := range keys {
		encKeys[i], _ = marshal(k)
	}
	var buf bytes.Buffer
	if len(rs.Rows) == 0 {
		buf.WriteString("[]\n")
	} else {
		buf.WriteString("[\n")
		for r, row := range rs.Rows {
			buf.WriteString("  {")
			for i := range keys {
				if i > 0 {
					buf.WriteString(", ")
				}
				buf.Write(encKeys[i])
				buf.WriteString(": ")
				var v any
				if i < len(row) {
					v = row[i]
				}
				b, err := marshal(v)
				if err != nil {
					return err
				}
				buf.Write(b)
			}
			buf.WriteString("}")
			if r < len(rs.Rows)-1 {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString("]\n")
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// marshal encodes v without escaping <, > and & (this is not HTML).
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// WriteResult writes result sets to w and server messages to msgs, in the
// order the server produced them. Row counts are skipped if hideCounts.
func WriteResult(w, msgs io.Writer, res *protocol.Result, opts Options, hideCounts bool) error {
	pending := res.Messages
	flush := func(upTo int) {
		for len(pending) > 0 && pending[0].After <= upTo {
			m := pending[0]
			pending = pending[1:]
			if m.Kind == "rows_affected" && hideCounts {
				continue
			}
			fmt.Fprintln(msgs, m.Text)
		}
	}
	for i, rs := range res.Sets {
		flush(i)
		if err := WriteOne(w, rs, i == 0, opts); err != nil {
			return err
		}
	}
	flush(len(res.Sets))
	return nil
}
