// Package cli wires up the dbc command line.
package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/nojan1/dbc/internal/client"
	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/output"
)

// exitError carries an exit code without printing anything further.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// Execute runs the CLI and returns the process exit code.
func Execute(version string) int {
	root := newRoot(version)
	err := root.Execute()
	if err == nil {
		return 0
	}
	var ee exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	fmt.Fprintln(os.Stderr, "dbc:", err)
	return 1
}

func newRoot(version string) *cobra.Command {
	root := &cobra.Command{
		Use:   "dbc",
		Short: "Query databases through named, persistent connections",
		Long: `dbc runs SQL against named database connections.

Connections are defined once with 'dbc conn add' and referred to by name.
The first query on a connection starts a background daemon (shared by all
connections) that keeps the database session open, so later calls skip the
connect/login cost and session state (temp tables, SET options, open
transactions) carries over between calls. Idle sessions are closed after
their idle timeout, and the daemon exits once nothing is left open.`,
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(
		newCompletionCmd(),
		newConnCmd(),
		newQueryCmd(),
		newRunCmd(),
		newSavedCmd(),
		newInteractiveCmd(),
		newTablesCmd(),
		newDescribeCmd(),
		newStatusCmd(),
		newDisconnectCmd(),
		newDaemonCmd(),
		newConfigCmd(),
	)
	return root
}

// outputFlag registers -o/--output on cmd.
func outputFlag(cmd *cobra.Command, dst *string) {
	cmd.Flags().StringVarP(dst, "output", "o", "", "output format: "+strings.Join(output.Formats, ", ")+`, or formatstring:TEMPLATE with {1} or {column} placeholders (default from config, $DBC_OUTPUT, or table)`)
	_ = cmd.RegisterFlagCompletionFunc("output", func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		// The template is typed after "formatstring:", so complete that
		// without a trailing space.
		fs := output.FormatString + ":"
		if toComplete != "" && strings.HasPrefix(fs, toComplete) {
			return []string{fs}, cobra.ShellCompDirectiveNoFileComp | cobra.ShellCompDirectiveNoSpace
		}
		if output.IsFormatString(toComplete) {
			return nil, cobra.ShellCompDirectiveNoFileComp | cobra.ShellCompDirectiveNoSpace
		}
		return append(append([]string{}, output.Formats...), fs), cobra.ShellCompDirectiveNoFileComp
	})
}

// resolveFormat picks the output format from flag, env, then config.
func resolveFormat(flag string, cfg *config.File) (string, error) {
	f := flag
	if f == "" {
		f = os.Getenv("DBC_OUTPUT")
	}
	if f == "" && cfg != nil {
		f = cfg.Settings.Output
	}
	if f == "" {
		f = output.Table
	}
	return f, output.Validate(f)
}

func newClient(cfg *config.File) (*client.Client, error) {
	return client.New(cfg.DefaultIdleTimeout())
}

// completeConnNames offers configured connection names.
func completeConnNames(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	cfg, err := config.Load()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return cfg.Names(), cobra.ShellCompDirectiveNoFileComp
}

func completeFirstConnName(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeConnNames(cmd, args, toComplete)
}
