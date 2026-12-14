package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/nojan1/dbc/internal/client"
	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/output"
)

func newQueryCmd() *cobra.Command {
	var (
		formatFlag string
		file       string
		noHeader   bool
		quiet      bool
		maxWidth   int
		timeout    time.Duration
		noDaemon   bool
	)
	cmd := &cobra.Command{
		Use:     "query NAME [SQL]",
		Aliases: []string{"q", "exec"},
		Short:   "Run SQL on a named connection",
		Long: `Run SQL on a named connection.

The SQL is taken from the arguments, from --file, or from stdin. Without any
of these on a terminal, an interactive session starts (see 'dbc i'). All result
sets are printed; messages (PRINT output, row counts, errors) go to stderr.
The exit status is 1 if the server reported any error.

With --output json, each result set is printed as a JSON array of objects;
multiple result sets yield consecutive JSON documents (jq handles this).`,
		Example: `  dbc query prod "SELECT TOP 10 * FROM sys.tables"
  dbc q prod -o json "SELECT name, create_date FROM sys.databases" | jq .
  dbc q prod -f migration.sql
  echo "SELECT @@VERSION" | dbc q prod -o plain --no-header`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: completeQueryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			format, err := resolveFormat(formatFlag, cfg)
			if err != nil {
				return err
			}
			if len(args) == 1 && file == "" && term.IsTerminal(int(os.Stdin.Fd())) {
				return runInteractive(cfg, name, replFlags{format: format, maxWidth: maxWidth})
			}
			sql, err := readSQL(args[1:], file)
			if err != nil {
				return err
			}
			return runSQL(cfg, name, sql, runOptions{
				format: format, noHeader: noHeader, quiet: quiet, maxWidth: maxWidth,
				timeout: timeout, noDaemon: noDaemon,
			})
		},
	}
	f := cmd.Flags()
	outputFlag(cmd, &formatFlag)
	f.StringVarP(&file, "file", "f", "", "read SQL from file ('-' for stdin)")
	f.BoolVar(&noHeader, "no-header", false, "omit column headers (table, plain, csv)")
	f.BoolVarP(&quiet, "quiet", "q", false, "do not print row counts")
	f.IntVarP(&maxWidth, "max-width", "w", 0, "truncate table cells to this width (0 = no limit)")
	f.DurationVarP(&timeout, "timeout", "t", 0, "cancel the query after this long (0 = no limit)")
	f.BoolVar(&noDaemon, "no-daemon", false, "connect directly for this call, bypassing the daemon")
	return cmd
}

type runOptions struct {
	format   string
	noHeader bool
	quiet    bool
	maxWidth int
	timeout  time.Duration
	noDaemon bool
}

// runSQL runs SQL on a connection and prints the result. The exit status is
// 1 if the server reported an error.
func runSQL(cfg *config.File, name, sql string, o runOptions) error {
	cl, err := newClient(cfg)
	if err != nil {
		return err
	}
	if os.Getenv("DBC_NO_DAEMON") != "" {
		o.noDaemon = true
	}
	res, err := cl.Query(cfg, name, sql, client.QueryOptions{Timeout: o.timeout, NoDaemon: o.noDaemon})
	if res != nil {
		opts := output.Options{Format: o.format, NoHeader: o.noHeader, MaxWidth: o.maxWidth}
		if werr := output.WriteResult(os.Stdout, os.Stderr, res, opts, o.quiet || o.format != output.Table); werr != nil {
			return werr
		}
		if err == nil && res.HasErrors() {
			return exitError{1}
		}
	}
	return err
}

func readSQL(args []string, file string) (string, error) {
	stdinTTY := term.IsTerminal(int(os.Stdin.Fd()))
	switch {
	case len(args) > 0 && file != "":
		return "", errors.New("give SQL either as arguments or with --file, not both")
	case len(args) > 0:
		return strings.Join(args, " "), nil
	case file == "-":
		if stdinTTY {
			fmt.Fprintln(os.Stderr, "reading SQL from stdin, end with Ctrl-D")
		}
		return readSQLFrom(os.Stdin, "stdin")
	case file != "":
		f, err := os.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		return readSQLFrom(f, file)
	case !stdinTTY:
		return readSQLFrom(os.Stdin, "stdin")
	default:
		return "", errors.New("no SQL given (pass it as an argument, with --file, or on stdin)")
	}
}

// readSQLFrom reads a whole script, dropping a UTF-8 byte order mark (common
// in files saved by SSMS and other Windows tools).
func readSQLFrom(r io.Reader, what string) (string, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", what, err)
	}
	sql := strings.TrimPrefix(string(b), "\uFEFF")
	if strings.TrimSpace(sql) == "" {
		return "", fmt.Errorf("no SQL in %s", what)
	}
	return sql, nil
}
