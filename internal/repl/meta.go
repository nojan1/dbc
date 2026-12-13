package repl

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/nojan1/dbc/internal/catalog"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

const helpText = `SQL: end a statement with ; or a line containing only GO (T-SQL), then Enter.
     Tab completes keywords, tables, columns, aliases (alias.<Tab>), schemas.
     Ctrl-C cancels the running query (or clears the input), Ctrl-D quits.
     Ctrl-R searches history.

Meta commands:
  \q, quit, exit       quit (the session stays open in the daemon)
  \?, help             this help
  \c NAME              switch to another connection
  \l                   list connections
  \dt [PATTERN]        list tables and views (PATTERN may use * and ?)
  \df [PATTERN]        list procedures and functions
  \d NAME              describe a table or view
  \o [FORMAT]          show or set output format: table, plain, json
  \timing              toggle query timing
  \pager               toggle paging of long output
  \refresh             reload table/column metadata for completion
  \i FILE              run SQL from a file`

var metaCommands = []sqlcomplete.Candidate{
	{Value: `\q`, Description: "quit"},
	{Value: `\?`, Description: "help"},
	{Value: `\c`, Description: "switch connection"},
	{Value: `\l`, Description: "list connections"},
	{Value: `\dt`, Description: "list tables and views"},
	{Value: `\df`, Description: "list procedures and functions"},
	{Value: `\d`, Description: "describe table"},
	{Value: `\o`, Description: "output format"},
	{Value: `\timing`, Description: "toggle timing"},
	{Value: `\pager`, Description: "toggle pager"},
	{Value: `\refresh`, Description: "reload completion metadata"},
	{Value: `\i`, Description: "run file"},
}

// meta runs a backslash command.
func (r *REPL) meta(text string) (quit, ok bool) {
	fields := strings.Fields(text)
	cmd, args := fields[0], fields[1:]
	arg := strings.TrimSpace(strings.TrimPrefix(text, cmd))
	arg = strings.TrimSuffix(arg, ";")
	switch cmd {
	case `\q`, `\quit`:
		return true, true
	case `\?`, `\h`, `\help`:
		fmt.Fprintln(r.out, helpText)
	case `\c`, `\connect`:
		if len(args) != 1 {
			r.printError(`usage: \c NAME`)
			return false, false
		}
		if err := r.connect(args[0]); err != nil {
			r.printError(err.Error())
			return false, false
		}
		fmt.Fprintf(r.out, "Connected to %s.\n", r.name)
	case `\l`:
		rs := protocol.ResultSet{Columns: cols("name", "driver", "server", "database")}
		for _, n := range r.cfg.Names() {
			c := r.cfg.Connections[n]
			server := c.Host
			if c.DSN != "" {
				server = "(dsn)"
			}
			name := n
			if n == r.name {
				name += " *"
			}
			rs.Rows = append(rs.Rows, []any{name, c.Driver, server, nullable(c.Database)})
		}
		r.printSet(rs)
	case `\dt`, `\df`:
		cat, err := r.ensureCatalog()
		if err != nil {
			r.printError(err.Error())
			return false, false
		}
		r.printSet(catalog.Objects(cat, r.dialect, arg, cmd == `\df`, false))
	case `\d`, `\describe`:
		if arg == "" {
			return r.meta(`\dt`)
		}
		cat, err := r.ensureCatalog()
		if err != nil {
			r.printError(err.Error())
			return false, false
		}
		title, rs, err := catalog.Describe(cat, r.dialect, arg)
		if err != nil {
			r.printError(err.Error() + " (try \\refresh)")
			return false, false
		}
		fmt.Fprintln(r.out, title)
		r.printSet(rs)
	case `\o`:
		if arg == "" {
			fmt.Fprintf(r.out, "output format: %s\n", r.opts.Output.Format)
			break
		}
		if err := output.Validate(arg); err != nil {
			r.printError(err.Error())
			return false, false
		}
		r.opts.Output.Format = arg
	case `\timing`:
		r.opts.Timing = !r.opts.Timing
		fmt.Fprintf(r.out, "timing is %s\n", onOff(r.opts.Timing))
	case `\pager`:
		r.opts.Pager = !r.opts.Pager
		fmt.Fprintf(r.out, "pager is %s\n", onOff(r.opts.Pager))
	case `\refresh`:
		if err := r.loadCatalog(true); err != nil {
			r.printError(err.Error())
			return false, false
		}
		cat, _ := r.ensureCatalog()
		fmt.Fprintf(r.out, "loaded %d objects from %s\n", len(cat.Objects), cat.Database)
	case `\i`, `\include`:
		if arg == "" {
			r.printError(`usage: \i FILE`)
			return false, false
		}
		b, err := os.ReadFile(arg)
		if err != nil {
			r.printError(err.Error())
			return false, false
		}
		return false, r.execute(string(b))
	default:
		r.printError(fmt.Sprintf("unknown command %s (\\? for help)", cmd))
		return false, false
	}
	return false, true
}

func (r *REPL) printSet(rs protocol.ResultSet) {
	var buf bytes.Buffer
	opts := r.opts.Output
	opts.NoHeader = false
	_ = output.Write(&buf, []protocol.ResultSet{rs}, opts)
	r.page(buf.Bytes())
}

func cols(names ...string) []protocol.Column {
	c := make([]protocol.Column, len(names))
	for i, n := range names {
		c[i] = protocol.Column{Name: n}
	}
	return c
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// completeMeta completes meta command names and their arguments.
func (r *REPL) completeMeta(src string) sqlcomplete.Result {
	trimmed := strings.TrimLeft(src, " \t")
	fields := strings.Fields(trimmed)
	endsInSpace := strings.HasSuffix(trimmed, " ")
	partial := ""
	if !endsInSpace && len(fields) > 0 {
		partial = fields[len(fields)-1]
	}

	var cands []sqlcomplete.Candidate
	switch {
	case len(fields) <= 1 && !endsInSpace:
		cands = append(cands, metaCommands...)
	case len(fields) == 1 || len(fields) == 2 && !endsInSpace:
		switch fields[0] {
		case `\c`, `\connect`:
			for _, n := range r.cfg.Names() {
				cands = append(cands, sqlcomplete.Candidate{Value: n, Description: r.cfg.Connections[n].Driver, Tag: "connections"})
			}
		case `\o`:
			for _, f := range output.Formats {
				cands = append(cands, sqlcomplete.Candidate{Value: f, Tag: "formats"})
			}
		case `\d`, `\describe`, `\dt`, `\df`:
			// Reuse SQL completion as if after FROM.
			c := r.completer()
			res := c.Complete("SELECT * FROM "+partial, len("SELECT * FROM ")+len(partial))
			return res
		}
	}
	out := cands[:0]
	for _, c := range cands {
		if strings.HasPrefix(strings.ToLower(c.Value), strings.ToLower(partial)) {
			out = append(out, c)
		}
	}
	return sqlcomplete.Result{Prefix: partial, Candidates: out}
}

// runPager pipes text through $DBC_PAGER, $PAGER or "less -SRFX".
func runPager(text []byte) error {
	pager := os.Getenv("DBC_PAGER")
	if pager == "" {
		pager = os.Getenv("PAGER")
	}
	if pager == "" {
		if _, err := exec.LookPath("less"); err != nil {
			return err
		}
		pager = "less -SRFX"
	}
	cmd := exec.Command("sh", "-c", pager)
	cmd.Stdin = bytes.NewReader(text)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
