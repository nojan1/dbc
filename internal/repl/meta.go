package repl

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/nojan1/dbc/internal/catalog"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/platform"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/saved"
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
  \o [FORMAT]          show or set output format: table, plain, csv, json,
                       or formatstring:TEMPLATE ({1} or {column} per row)
  \timing              toggle query timing
  \pager               toggle paging of long output
  \refresh             reload table/column metadata for completion
  \i FILE              run SQL from a file

Saved queries (see 'dbc saved --help'):
  \saved [PATTERN]     list saved queries
  \run NAME [P=V ...]  run one on this connection; asks for missing parameters
  \save NAME           save the last statement (opens $EDITOR)
  \edit NAME           create or change a saved query in $EDITOR`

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
	{Value: `\saved`, Description: "list saved queries"},
	{Value: `\run`, Description: "run a saved query"},
	{Value: `\save`, Description: "save the last statement"},
	{Value: `\edit`, Description: "edit a saved query"},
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
	case `\saved`:
		list, err := saved.List()
		if err != nil {
			r.printError(err.Error())
			return false, false
		}
		rs := protocol.ResultSet{Columns: cols("name", "description", "parameters", "connection")}
		for _, q := range list {
			if arg != "" && !strings.Contains(strings.ToLower(q.Name), strings.ToLower(arg)) {
				continue
			}
			var specs []string
			for _, p := range q.Params {
				specs = append(specs, p.Spec())
			}
			rs.Rows = append(rs.Rows, []any{q.Name, nullable(q.Description), nullable(strings.Join(specs, ", ")), nullable(q.Connection)})
		}
		r.printSet(rs)
	case `\run`:
		return false, r.runSaved(arg)
	case `\save`, `\edit`:
		return false, r.editSaved(cmd, args)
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
			cands = append(cands, sqlcomplete.Candidate{Value: output.FormatString + ":", Description: "{1} or {column} per row", Tag: "formats"})
		case `\run`, `\edit`, `\save`:
			list, _ := saved.List()
			for _, q := range list {
				cands = append(cands, sqlcomplete.Candidate{Value: q.Name, Description: q.Description, Tag: "saved queries"})
			}
		case `\d`, `\describe`, `\dt`, `\df`:
			// Reuse SQL completion as if after FROM.
			c := r.completer()
			res := c.Complete("SELECT * FROM "+partial, len("SELECT * FROM ")+len(partial))
			return res
		}
	}
	if len(fields) >= 2 && fields[0] == `\run` && (len(fields) > 2 || endsInSpace) && !strings.Contains(partial, "=") {
		if q, err := saved.Load(fields[1]); err == nil {
			for _, p := range q.Params {
				desc := p.Type
				if !p.Required() {
					desc += ", optional"
				}
				cands = append(cands, sqlcomplete.Candidate{Value: p.Name + "=", Description: desc, Tag: "parameters"})
			}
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

// runSaved runs a saved query on the current connection.
func (r *REPL) runSaved(arg string) bool {
	words, err := saved.SplitArgs(arg)
	if err != nil || len(words) == 0 {
		r.printError(`usage: \run NAME [PARAM=VALUE ...]`)
		return false
	}
	q, err := saved.Load(words[0])
	if err != nil {
		r.printError(err.Error())
		return false
	}
	conn, params, err := saved.SplitRunArgs(words[1:])
	if err == nil && conn != "" {
		err = fmt.Errorf("%q: parameters are NAME=VALUE (\\run uses the current connection; switch with \\c)", conn)
	}
	if err == nil && r.tty && len(q.Missing(params)) > 0 {
		err = saved.Prompt(q, params, os.Stdin, r.out)
	}
	var sql string
	if err == nil {
		sql, err = q.Render(saved.Target{Driver: r.drv.Name(), Dialect: r.dialect}, params)
	}
	if err != nil {
		r.printError(err.Error())
		return false
	}
	return r.run(sql)
}

// editSaved implements \save NAME (the last statement) and \edit NAME.
func (r *REPL) editSaved(cmd string, args []string) bool {
	if len(args) != 1 {
		r.printError("usage: " + cmd + " NAME")
		return false
	}
	if !r.tty {
		r.printError(cmd + " needs a terminal (it opens an editor)")
		return false
	}
	name := args[0]
	exists := saved.Exists(name)
	var text string
	switch {
	case cmd == `\save` && exists:
		r.printError(fmt.Sprintf("saved query %q already exists; change it with \\edit %s", name, name))
		return false
	case cmd == `\save` && strings.TrimSpace(r.lastSQL) == "":
		r.printError("nothing to save yet: run a statement first")
		return false
	case cmd == `\save`:
		text = saved.Template(r.name, r.lastSQL)
	case exists:
		p, err := saved.Path(name)
		if err == nil {
			var b []byte
			b, err = os.ReadFile(p)
			text = string(b)
		}
		if err != nil {
			r.printError(err.Error())
			return false
		}
	default:
		text = saved.Template(r.name, "")
	}
	lexFor := func(q *saved.Query) sqlcomplete.Lex { return r.dialect.Lex }
	q, warnings, err := saved.Edit(name, text, !exists && cmd != `\save`, lexFor, os.Stdin, r.out)
	if err != nil {
		r.printError(err.Error())
		return false
	}
	for _, w := range warnings {
		fmt.Fprintln(r.errw, "warning:", w)
	}
	fmt.Fprintf(r.out, "saved query %q to %s\n", name, q.Path)
	return true
}

// runPager pipes text through $DBC_PAGER, $PAGER or the platform default
// ("less -SRFX"; none on Windows).
func runPager(text []byte) error {
	pager := os.Getenv("DBC_PAGER")
	if pager == "" {
		pager = os.Getenv("PAGER")
	}
	if pager == "" {
		if platform.DefaultPager == "" {
			return errors.New("no pager configured")
		}
		if _, err := exec.LookPath("less"); err != nil {
			return err
		}
		pager = platform.DefaultPager
	}
	cmd := platform.Shell(pager)
	cmd.Stdin = bytes.NewReader(text)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
