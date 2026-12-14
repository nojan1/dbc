package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/nojan1/dbc/internal/catalog"
	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/driver"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// loadCatalog fetches a connection's catalog through the daemon.
func loadCatalog(name string, refresh bool) (*protocol.Catalog, sqlcomplete.Dialect, *config.File, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, sqlcomplete.Dialect{}, nil, err
	}
	conn, err := cfg.Get(name)
	if err != nil {
		return nil, sqlcomplete.Dialect{}, nil, err
	}
	drv, err := driver.Get(conn.Driver)
	if err != nil {
		return nil, sqlcomplete.Dialect{}, nil, err
	}
	cl, err := newClient(cfg)
	if err != nil {
		return nil, sqlcomplete.Dialect{}, nil, err
	}
	cat, err := cl.Catalog(context.Background(), cfg, name, refresh)
	if err != nil {
		return nil, sqlcomplete.Dialect{}, nil, fmt.Errorf("%s: %w", name, err)
	}
	return cat, drv.Dialect(), cfg, nil
}

func newTablesCmd() *cobra.Command {
	var (
		formatFlag string
		noHeader   bool
		routines   bool
		system     bool
		refresh    bool
	)
	cmd := &cobra.Command{
		Use:     "tables NAME [PATTERN]",
		Aliases: []string{"ls", "dt"},
		Short:   "List tables and views (or procedures and functions)",
		Long: `List the tables and views of a connection's current database.

PATTERN filters by name: with * or ? it is a glob matched against "name" and
"schema.name", otherwise a case-insensitive substring of "schema.name".
System schemas (sys, INFORMATION_SCHEMA) are listed when a pattern is given
or with --system.

The list comes from metadata cached in the daemon; --refresh reloads it.`,
		Example: `  dbc tables prod
  dbc tables prod 'sales.*' -o plain --no-header
  dbc tables prod --routines usp_`,
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: completeConnThenObject,
		RunE: func(cmd *cobra.Command, args []string) error {
			cat, d, cfg, err := loadCatalog(args[0], refresh)
			if err != nil {
				return err
			}
			format, err := resolveFormat(formatFlag, cfg)
			if err != nil {
				return err
			}
			pattern := ""
			if len(args) == 2 {
				pattern = args[1]
			}
			rs := catalog.Objects(cat, d, pattern, routines, system)
			return output.Write(os.Stdout, []protocol.ResultSet{rs}, output.Options{Format: format, NoHeader: noHeader})
		},
	}
	outputFlag(cmd, &formatFlag)
	cmd.Flags().BoolVar(&noHeader, "no-header", false, "omit column headers (table, plain, csv)")
	cmd.Flags().BoolVarP(&routines, "routines", "r", false, "list procedures and functions instead")
	cmd.Flags().BoolVar(&system, "system", false, "include system schemas")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "reload metadata from the database")
	return cmd
}

func newDescribeCmd() *cobra.Command {
	var (
		formatFlag string
		refresh    bool
	)
	cmd := &cobra.Command{
		Use:               "describe NAME TABLE",
		Aliases:           []string{"desc", "d"},
		Short:             "Show the columns of a table or view",
		Example:           "  dbc describe prod dbo.Customers\n  dbc desc prod orders -o json",
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: completeConnThenObject,
		RunE: func(cmd *cobra.Command, args []string) error {
			cat, d, cfg, err := loadCatalog(args[0], refresh)
			if err != nil {
				return err
			}
			format, err := resolveFormat(formatFlag, cfg)
			if err != nil {
				return err
			}
			title, rs, err := catalog.Describe(cat, d, args[1])
			if err != nil {
				return err
			}
			if format == output.Table {
				fmt.Println(title)
			}
			return output.Write(os.Stdout, []protocol.ResultSet{rs}, output.Options{Format: format})
		},
	}
	outputFlag(cmd, &formatFlag)
	cmd.Flags().BoolVar(&refresh, "refresh", false, "reload metadata from the database")
	return cmd
}

// --- shell completion backed by the catalog ---

// completionCatalog loads the catalog for shell completion: quickly, and
// without ever prompting.
func completionCatalog(name string) (*sqlcomplete.Completer, bool) {
	cfg, err := config.Load()
	if err != nil {
		return nil, false
	}
	conn, err := cfg.Get(name)
	if err != nil {
		return nil, false
	}
	drv, err := driver.Get(conn.Driver)
	if err != nil {
		return nil, false
	}
	var cat *protocol.Catalog
	if cl, err := newClient(cfg); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cat, _ = cl.CatalogQuiet(ctx, cfg, name)
		cancel()
	}
	// Without a catalog we still complete keywords.
	return sqlcomplete.New(drv.Dialect(), cat), true
}

// completeConnThenObject completes a connection name, then a table name.
func completeConnThenObject(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return completeConnNames(cmd, args, toComplete)
	}
	if len(args) > 1 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	c, ok := completionCatalog(args[0])
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if routines, _ := cmd.Flags().GetBool("routines"); routines {
		return shellCandidates(c.Complete("EXEC "+toComplete, len("EXEC ")+len(toComplete)), toComplete)
	}
	return shellCandidates(c.Complete("SELECT * FROM "+toComplete, len("SELECT * FROM ")+len(toComplete)), toComplete)
}

// completeQueryArgs completes the connection name, then the SQL. The SQL may
// be one quoted argument ("SELECT * FROM Cu<Tab>") or several unquoted
// words (SELECT name FROM Cu<Tab>); either way the completer sees the whole
// statement typed so far.
func completeQueryArgs(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return completeConnNames(cmd, args, toComplete)
	}
	if f, _ := cmd.Flags().GetString("file"); f != "" {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	c, ok := completionCatalog(args[0])
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	// fish passes a word typed inside quotes with its opening quote
	// ("SELECT * FROM Cu) but matches candidates against the unquoted text,
	// so the quote belongs to the shell: drop it.
	word := toComplete
	if strings.HasPrefix(word, `"`) || strings.HasPrefix(word, "'") {
		word = word[1:]
	}
	src := strings.Join(append(append([]string{}, args[1:]...), word), " ")
	cands, dir := shellCandidates(c.Complete(src, len(src)), word)
	if word != toComplete {
		// With NoSpace, cobra's fish script filters against the raw token
		// (quote included) and finds nothing; fish handles quotes itself.
		dir &^= cobra.ShellCompDirectiveNoSpace
	}
	return cands, dir
}

// shellCandidates turns completer results into replacements for the whole
// shell word toComplete ("value<TAB>description" lines).
func shellCandidates(res sqlcomplete.Result, toComplete string) ([]string, cobra.ShellCompDirective) {
	dir := cobra.ShellCompDirectiveNoFileComp
	if len(res.Candidates) == 0 || len(res.Prefix) > len(toComplete) {
		return nil, dir
	}
	sqlcomplete.SortCandidates(res.Candidates)
	lead := toComplete[:len(toComplete)-len(res.Prefix)]
	out := make([]string, 0, len(res.Candidates))
	allOpen := true
	for _, c := range res.Candidates {
		v := lead + c.Value
		if !strings.HasSuffix(v, ".") && !strings.HasSuffix(v, "(") {
			allOpen = false
		}
		if c.Description != "" {
			v += "\t" + c.Description
		}
		out = append(out, v)
	}
	// "schema." or "COUNT(" continue the same word: no trailing space.
	if allOpen {
		dir |= cobra.ShellCompDirectiveNoSpace
	}
	return out, dir
}
