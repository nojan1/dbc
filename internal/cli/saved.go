package cli

import (
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/driver"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/saved"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

func newRunCmd() *cobra.Command {
	var (
		formatFlag string
		noHeader   bool
		quiet      bool
		maxWidth   int
		timeout    time.Duration
		noDaemon   bool
		dryRun     bool
	)
	cmd := &cobra.Command{
		Use:   "run QUERY [CONNECTION] [PARAM=VALUE...]",
		Short: "Run a saved query",
		Long: `Run a saved query (see 'dbc saved').

Arguments containing '=' set parameters; another argument names the
connection, which defaults to the query's "-- connection:" setting. Values
are checked against the declared types and inserted as properly quoted
literals. Missing required parameters are asked for on a terminal.`,
		Example: `  dbc run active-sessions
  dbc run orders/by-customer staging customer=42 since=2026-01-01 -o json
  dbc run orders/by-customer customer=42 --dry-run`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: completeRunArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			q, err := saved.Load(args[0])
			if err != nil {
				return err
			}
			connName, params, err := saved.SplitRunArgs(args[1:])
			if err != nil {
				return err
			}
			if connName == "" {
				connName = q.Connection
			}
			if connName == "" {
				return fmt.Errorf("query %s has no default connection; give one: dbc run %s CONNECTION", q.Name, q.Name)
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			conn, err := cfg.Get(connName)
			if err != nil {
				return err
			}
			drv, err := driver.Get(conn.Driver)
			if err != nil {
				return err
			}
			if len(q.Missing(params)) > 0 && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd())) {
				if err := saved.Prompt(q, params, os.Stdin, os.Stderr); err != nil {
					return err
				}
			}
			sql, err := q.Render(saved.Target{Driver: drv.Name(), Dialect: drv.Dialect()}, params)
			if err != nil {
				return err
			}
			if dryRun {
				fmt.Print(strings.TrimRight(sql, "\n") + "\n")
				return nil
			}
			format, err := resolveFormat(formatFlag, cfg)
			if err != nil {
				return err
			}
			return runSQL(cfg, connName, sql, runOptions{
				format: format, noHeader: noHeader, quiet: quiet, maxWidth: maxWidth,
				timeout: timeout, noDaemon: noDaemon,
			})
		},
	}
	f := cmd.Flags()
	outputFlag(cmd, &formatFlag)
	f.BoolVar(&noHeader, "no-header", false, "omit column headers (table, plain, csv)")
	f.BoolVarP(&quiet, "quiet", "q", false, "do not print row counts")
	f.IntVarP(&maxWidth, "max-width", "w", 0, "truncate table cells to this width (0 = no limit)")
	f.DurationVarP(&timeout, "timeout", "t", 0, "cancel the query after this long (0 = no limit)")
	f.BoolVar(&noDaemon, "no-daemon", false, "connect directly for this call, bypassing the daemon")
	f.BoolVarP(&dryRun, "dry-run", "n", false, "print the SQL with parameters filled in instead of running it")
	return cmd
}

func newSavedCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "saved",
		Aliases: []string{"queries"},
		Short:   "Manage saved queries",
		Long: `Manage saved queries: SQL files in the queries folder next to the
configuration file (or $DBC_QUERIES_DIR), run with 'dbc run NAME'.
Names may contain '/' to group queries in folders.

Settings are "-- key: value" comment lines at the top of the file:

  -- description: Orders for a customer since a date
  -- connection: prod                      default connection for 'dbc run'
  -- driver: mssql                         optional: only run on this database type
  -- param: customer int                   required
  -- param: since date = 2026-01-01        with a default
  -- param: status text?                   optional (NULL when not given)
  SELECT ... WHERE CustomerId = :customer AND Created >= :since

Parameter types: int, number, text, date, timestamp, bool, ident (a quoted
table/column name, may be schema.name), raw (inserted as-is: no checking or
quoting), and list<int|number|text|date> for IN :name.`,
	}
	cmd.AddCommand(newSavedListCmd(), newSavedShowCmd(), newSavedAddCmd(), newSavedEditCmd(), newSavedRmCmd())
	return cmd
}

func newSavedListCmd() *cobra.Command {
	var formatFlag string
	cmd := &cobra.Command{
		Use:     "list [PATTERN]",
		Aliases: []string{"ls"},
		Short:   "List saved queries (PATTERN: substring, or glob with * and ?)",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			format, err := resolveFormat(formatFlag, cfg)
			if err != nil {
				return err
			}
			pattern := ""
			if len(args) == 1 {
				pattern = args[0]
			}
			list, err := saved.List()
			if err != nil {
				return err
			}
			rs := savedTable(list, pattern)
			if len(rs.Rows) == 0 && format == output.Table {
				dir, _ := saved.Dir()
				fmt.Fprintf(os.Stderr, "no saved queries in %s (add one with 'dbc saved add' or 'dbc saved edit')\n", dir)
				return nil
			}
			return output.Write(os.Stdout, []protocol.ResultSet{rs}, output.Options{Format: format})
		},
	}
	outputFlag(cmd, &formatFlag)
	return cmd
}

// savedTable lists queries matching pattern (substring, or glob if it has
// wildcards).
func savedTable(list []*saved.Query, pattern string) protocol.ResultSet {
	rs := protocol.ResultSet{Columns: cols("name", "description", "parameters", "connection"), Rows: [][]any{}}
	for _, q := range list {
		if !matchName(q.Name, pattern) {
			continue
		}
		var specs []string
		for _, p := range q.Params {
			specs = append(specs, p.Spec())
		}
		rs.Rows = append(rs.Rows, []any{q.Name, nullable(q.Description), nullable(strings.Join(specs, ", ")), nullable(q.Connection)})
	}
	return rs
}

func matchName(name, pattern string) bool {
	if pattern == "" {
		return true
	}
	if strings.ContainsAny(pattern, "*?[") {
		ok, _ := path.Match(strings.ToLower(pattern), strings.ToLower(name))
		return ok
	}
	return strings.Contains(strings.ToLower(name), strings.ToLower(pattern))
}

func newSavedShowCmd() *cobra.Command {
	var showPath bool
	cmd := &cobra.Command{
		Use:               "show NAME",
		Aliases:           []string{"cat"},
		Short:             "Print a saved query",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeSavedName,
		RunE: func(cmd *cobra.Command, args []string) error {
			q, err := saved.Load(args[0])
			if err != nil {
				return err
			}
			if showPath {
				fmt.Println(q.Path)
				return nil
			}
			fmt.Print(strings.TrimRight(q.Text, "\n") + "\n")
			return nil
		},
	}
	cmd.Flags().BoolVar(&showPath, "path", false, "print the file's path instead")
	return cmd
}

func newSavedAddCmd() *cobra.Command {
	var (
		file        string
		description string
		connection  string
		drv         string
		params      []string
		force       bool
	)
	cmd := &cobra.Command{
		Use:   "add NAME [SQL]",
		Short: "Save a query from arguments, --file or stdin",
		Long: `Save a query from arguments, --file or stdin.

Settings can be part of the SQL ("-- param: ..." lines at the top) or given
with the flags below, which add such lines.`,
		Example: `  dbc saved add active-sessions --connection prod "SELECT * FROM sys.dm_exec_sessions WHERE is_user_process = 1"
  dbc saved add orders/by-customer -f by-customer.sql
  dbc saved add big-tables -d "Largest tables" --param "n int = 10" "SELECT TOP (:n) ..."`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: completeSavedName,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := saved.ValidateName(name); err != nil {
				return err
			}
			if saved.Exists(name) && !force {
				return fmt.Errorf("saved query %q already exists (use --force to replace it, or 'dbc saved edit')", name)
			}
			sql, err := readSQL(args[1:], file)
			if err != nil {
				return err
			}
			var header strings.Builder
			if description != "" {
				header.WriteString("-- description: " + description + "\n")
			}
			if connection != "" {
				header.WriteString("-- connection: " + connection + "\n")
			}
			if drv != "" {
				d, err := driver.Get(drv)
				if err != nil {
					return err
				}
				header.WriteString("-- driver: " + d.Name() + "\n")
			}
			for _, p := range params {
				header.WriteString("-- param: " + p + "\n")
			}
			text := header.String() + strings.TrimRight(sql, "\n") + "\n"
			q, err := saved.Parse(name, text)
			if err != nil {
				return err
			}
			warnings, err := q.Check(lexFor(q))
			if err != nil {
				return err
			}
			if q, err = saved.Save(name, text); err != nil {
				return err
			}
			printWarnings(warnings)
			fmt.Fprintf(os.Stderr, "saved query %q to %s\n", name, q.Path)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&file, "file", "f", "", "read the SQL from a file ('-' for stdin)")
	f.StringVarP(&description, "description", "d", "", "description")
	f.StringVar(&connection, "connection", "", "default connection")
	f.StringVar(&drv, "driver", "", "only allow running on this database type")
	f.StringArrayVar(&params, "param", nil, `declare a parameter: "NAME TYPE[?] [= DEFAULT]" (repeatable)`)
	f.BoolVar(&force, "force", false, "replace an existing saved query")
	_ = cmd.RegisterFlagCompletionFunc("connection", completeConnNames)
	_ = cmd.RegisterFlagCompletionFunc("driver", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return driver.Names(), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func newSavedEditCmd() *cobra.Command {
	var connection string
	cmd := &cobra.Command{
		Use:   "edit NAME",
		Short: "Create or change a saved query in $VISUAL / $EDITOR",
		Long: `Create or change a saved query in $VISUAL / $EDITOR (default vi).
The query is saved when the editor exits, if it is valid; otherwise you
can edit it again.`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeSavedName,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := saved.ValidateName(name); err != nil {
				return err
			}
			text, isNew := "", !saved.Exists(name)
			if isNew {
				text = saved.Template(connection, "")
			} else {
				q, err := saved.Load(name)
				if err != nil {
					// A broken file can still be edited to fix it.
					p, perr := saved.Path(name)
					if perr != nil {
						return err
					}
					b, rerr := os.ReadFile(p)
					if rerr != nil {
						return err
					}
					text = string(b)
				} else {
					text = q.Text
				}
			}
			q, warnings, err := saved.Edit(name, text, isNew, lexFor, os.Stdin, os.Stderr)
			if errors.Is(err, saved.ErrUnchanged) {
				fmt.Fprintln(os.Stderr, err)
				return nil
			}
			if err != nil {
				return err
			}
			printWarnings(warnings)
			fmt.Fprintf(os.Stderr, "saved query %q to %s\n", name, q.Path)
			return nil
		},
	}
	cmd.Flags().StringVar(&connection, "connection", "", "default connection for a new query")
	_ = cmd.RegisterFlagCompletionFunc("connection", completeConnNames)
	return cmd
}

func newSavedRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "rm NAME...",
		Aliases:           []string{"remove", "delete"},
		Short:             "Delete saved queries",
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: completeSavedName,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, name := range args {
				if err := saved.Remove(name); err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "deleted saved query %q\n", name)
			}
			return nil
		},
	}
}

// lexFor picks the lexer to find a query's placeholders with: that of its
// driver setting, else of its default connection, else a permissive one.
func lexFor(q *saved.Query) sqlcomplete.Lex {
	name := q.Driver
	if name == "" && q.Connection != "" {
		if cfg, err := config.Load(); err == nil {
			if c, err := cfg.Get(q.Connection); err == nil {
				name = c.Driver
			}
		}
	}
	if d, err := driver.Get(name); err == nil && name != "" {
		return d.Dialect().Lex
	}
	return sqlcomplete.Permissive
}

func printWarnings(ws []string) {
	for _, w := range ws {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
}

// --- completion ---

func completeSavedName(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return savedNameCandidates(), cobra.ShellCompDirectiveNoFileComp
}

func savedNameCandidates() []string {
	list, _ := saved.List()
	out := make([]string, 0, len(list))
	for _, q := range list {
		if q.Description != "" {
			out = append(out, q.Name+"\t"+q.Description)
		} else {
			out = append(out, q.Name)
		}
	}
	return out
}

// completeRunArgs: the query name, then parameters (NAME=) and, once, a
// connection.
func completeRunArgs(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return savedNameCandidates(), cobra.ShellCompDirectiveNoFileComp
	}
	q, err := saved.Load(args[0])
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	conn, given, _ := saved.SplitRunArgs(args[1:])
	if k, _, ok := strings.Cut(toComplete, "="); ok {
		if p, found := q.Param(k); found && p.Type == "bool" {
			return []string{k + "=true", k + "=false"}, cobra.ShellCompDirectiveNoFileComp
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var params, conns []string
	for _, p := range q.Params {
		if _, done := given[p.Name]; !done && strings.HasPrefix(p.Name, toComplete) {
			desc := p.Type
			if !p.Required() {
				desc += ", optional"
			}
			params = append(params, p.Name+"=\t"+desc)
		}
	}
	if conn == "" {
		if cfg, err := config.Load(); err == nil {
			for _, n := range cfg.Names() {
				if strings.HasPrefix(n, toComplete) {
					conns = append(conns, n+"\t"+cfg.Connections[n].Driver+" connection")
				}
			}
		}
	}
	sort.Strings(params)
	dir := cobra.ShellCompDirectiveNoFileComp
	if len(conns) == 0 && len(params) > 0 {
		dir |= cobra.ShellCompDirectiveNoSpace // NAME= is followed by the value
	}
	return append(params, conns...), dir
}
