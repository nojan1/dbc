package cli

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/repl"
)

type replFlags struct {
	format   string
	maxWidth int
	noPager  bool
	timing   bool
	noColor  bool
}

func newInteractiveCmd() *cobra.Command {
	var f replFlags
	cmd := &cobra.Command{
		Use:     "interactive NAME",
		Aliases: []string{"i", "repl", "shell"},
		Short:   "Start an interactive SQL session with completion",
		Long: `Start an interactive SQL session on a named connection.

Statements can span lines and run when they end with ';' (or with a GO line
for SQL Server). Tab completes keywords, schemas, tables, columns and
aliases using metadata cached in the daemon. Type \? for meta commands.

The session lives in the daemon, so it is shared with 'dbc query' calls on
the same connection and survives leaving the interactive mode.

When stdin is not a terminal, statements are read from it and executed one
by one (the exit status is 1 if any failed).`,
		Example: `  dbc i prod
  dbc i prod -o json --timing`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeFirstConnName,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return runInteractive(cfg, args[0], f)
		},
	}
	fl := cmd.Flags()
	outputFlag(cmd, &f.format)
	fl.IntVarP(&f.maxWidth, "max-width", "w", 0, "truncate table cells to this width (0 = no limit)")
	fl.BoolVar(&f.noPager, "no-pager", false, "never page long output")
	fl.BoolVar(&f.timing, "timing", false, "print how long each statement took")
	fl.BoolVar(&f.noColor, "no-color", false, "disable colors (also $NO_COLOR)")
	return cmd
}

func runInteractive(cfg *config.File, name string, f replFlags) error {
	format, err := resolveFormat(f.format, cfg)
	if err != nil {
		return err
	}
	cl, err := newClient(cfg)
	if err != nil {
		return err
	}
	err = repl.Run(cfg, cl, name, repl.Options{
		Output:  output.Options{Format: format, MaxWidth: f.maxWidth},
		Pager:   !f.noPager,
		Timing:  f.timing,
		NoColor: f.noColor || os.Getenv("NO_COLOR") != "",
		History: repl.DefaultHistoryPath(),
	})
	if code, ok := repl.ExitCode(err); ok {
		return exitError{code}
	}
	return err
}
