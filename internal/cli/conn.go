package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/nojan1/dbc/internal/client"
	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/driver"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/protocol"
)

func newConnCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "conn",
		Aliases: []string{"connection", "connections"},
		Short:   "Manage named connections",
	}
	cmd.AddCommand(newConnAddCmd(), newConnListCmd(), newConnShowCmd(), newConnRmCmd(), newConnTestCmd())
	return cmd
}

func newConnAddCmd() *cobra.Command {
	var (
		c           config.Connection
		params      []string
		idle        time.Duration
		askPassword bool
		force       bool
		test        bool
	)
	cmd := &cobra.Command{
		Use:   "add NAME [CONNECTION-STRING]",
		Short: "Add (or with --force, replace) a named connection",
		Long: `Add (or with --force, replace) a named connection.

The connection can be described with flags, with a connection string, or
both: flags given explicitly override the parts of the string. The database
type is detected from the string where possible. Accepted strings:

  postgres://user:pw@host:5432/db?sslmode=require    host=h port=5432 dbname=db user=u
  mysql://user:pw@host:3306/db                       user:pw@tcp(host:3306)/db?tls=true
  sqlserver://user:pw@host:1433/instance?database=db
  Server=tcp:host,1433;Database=db;User Id=u;Password=pw
  jdbc:postgresql://..., jdbc:mysql://..., jdbc:sqlserver://host:1433;databaseName=db

The string is split into host, user, database, parameters, ... and stored
that way. A password in it is stored in plain text; leave it out and use
--password-cmd or --ask-password instead. --dsn stores a driver DSN verbatim.`,
		Example: `  dbc conn add prod --host db.example.com --user app --database Sales --ask-password
  dbc conn add app 'postgres://app@db.example.com/app?sslmode=require' --password-cmd 'pass show db/app'
  dbc conn add shop 'Server=tcp:sql1,1433;Database=Shop;User Id=sa' --ask-password
  dbc conn add local --host 'localhost\SQLEXPRESS' --user sa --password-cmd 'pass show db/local'
  dbc conn add dev --host 127.0.0.1 --port 1433 --user sa --param encrypt=disable
  dbc conn add raw --dsn 'sqlserver://sa:secret@localhost?database=master'
  dbc conn add pg --driver postgres --host localhost --user app --database app --password-cmd 'pass show db/pg'
  dbc conn add pglocal --driver postgres --host /run/postgresql --database mydb`,
		Args: cobra.RangeArgs(1, 2),
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := config.ValidateName(name); err != nil {
				return err
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			if _, exists := cfg.Connections[name]; exists && !force {
				return fmt.Errorf("connection %q already exists (use --force to replace it)", name)
			}
			if len(args) == 2 {
				if err := applyConnString(cmd, &c, args[1], askPassword); err != nil {
					return err
				}
			}
			drv, err := driver.Get(c.Driver)
			if err != nil {
				return err
			}
			c.Driver = drv.Name()
			if c.Password != "" && c.PasswordCmd != "" {
				return errors.New("--password and --password-cmd are mutually exclusive")
			}
			if len(params) > 0 {
				if c.Params == nil {
					c.Params = map[string]string{}
				}
				for _, p := range params {
					k, v, ok := strings.Cut(p, "=")
					if !ok || k == "" {
						return fmt.Errorf("invalid --param %q, expected key=value", p)
					}
					c.Params[k] = v
				}
			}
			if askPassword {
				if c.PasswordCmd != "" || c.Password != "" {
					return errors.New("--ask-password cannot be combined with --password or --password-cmd")
				}
				if c.Password, err = readPassword(fmt.Sprintf("Password for %s: ", name)); err != nil {
					return err
				}
			}
			c.IdleTimeout = config.Duration(idle)
			// Validate that a DSN can be produced (without running password_cmd).
			if c.DSN == "" {
				if _, err := drv.BuildDSN(&c, ""); err != nil {
					return err
				}
			}
			cfg.Connections[name] = &c
			if err := cfg.Save(); err != nil {
				return err
			}
			p, _ := config.Path()
			fmt.Fprintf(os.Stderr, "saved connection %q to %s\n", name, p)
			if c.Password != "" {
				fmt.Fprintln(os.Stderr, "note: the password is stored in plain text (file mode 0600); consider --password-cmd")
			}
			if test {
				return testConn(cfg, name)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&c.Driver, "driver", "mssql", "database driver ("+strings.Join(driver.Names(), ", ")+")")
	f.StringVar(&c.Host, "host", "", `server host (mssql: 'host\instance' selects a named instance)`)
	f.IntVar(&c.Port, "port", 0, "server port (default: driver default)")
	f.StringVarP(&c.User, "user", "u", "", "user name")
	f.StringVar(&c.Password, "password", "", "password (stored in plain text)")
	f.StringVar(&c.PasswordCmd, "password-cmd", "", "shell command printing the password, run on each (re)connect")
	f.BoolVar(&askPassword, "ask-password", false, "prompt for the password")
	f.StringVarP(&c.Database, "database", "d", "", "database name")
	f.StringArrayVar(&params, "param", nil, "extra driver parameter key=value (repeatable)")
	f.StringVar(&c.DSN, "dsn", "", "full driver DSN; overrides host/user/... options")
	f.DurationVar(&idle, "idle-timeout", 0, "close the session after this much inactivity (default: global setting)")
	f.BoolVar(&force, "force", false, "replace an existing connection")
	f.BoolVar(&test, "test", false, "connect once after saving")
	_ = cmd.RegisterFlagCompletionFunc("driver", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return driver.Names(), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

// applyConnString fills the fields of c that were not given as flags from a
// connection string.
func applyConnString(cmd *cobra.Command, c *config.Connection, s string, askPassword bool) error {
	f := cmd.Flags()
	if c.DSN != "" {
		return errors.New("give either a connection string or --dsn, not both")
	}
	hint := ""
	if f.Changed("driver") {
		hint = c.Driver
	}
	p, err := driver.ParseConnString(s, hint)
	if err != nil {
		return err
	}
	if p.Password != "" && !f.Changed("password") && (c.PasswordCmd != "" || askPassword) {
		return errors.New("the connection string contains a password; remove it to use --password-cmd or --ask-password")
	}
	take := func(flag string, dst *string, v string) {
		if !f.Changed(flag) {
			*dst = v
		}
	}
	take("driver", &c.Driver, p.Driver)
	take("host", &c.Host, p.Host)
	take("user", &c.User, p.User)
	take("password", &c.Password, p.Password)
	take("database", &c.Database, p.Database)
	if !f.Changed("port") {
		c.Port = p.Port
	}
	c.Params = p.Params // --param entries are applied on top
	return nil
}

func readPassword(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("--ask-password needs a terminal")
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func newConnListCmd() *cobra.Command {
	var formatFlag string
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List connections (and whether the daemon has them open)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			format, err := resolveFormat(formatFlag, cfg)
			if err != nil {
				return err
			}
			open := map[string]bool{}
			if cl, err := newClient(cfg); err == nil {
				if resp, err := cl.DoIfRunning(&protocol.Request{Op: protocol.OpStatus}); err == nil && resp.Status != nil {
					for _, c := range resp.Status.Connections {
						open[c.Name] = true
					}
				}
			}
			rs := protocol.ResultSet{Columns: cols("name", "driver", "server", "database", "user", "idle_timeout", "open")}
			for _, name := range cfg.Names() {
				c := cfg.Connections[name]
				rs.Rows = append(rs.Rows, []any{
					name, c.Driver, server(c), nullable(c.Database), nullable(c.User),
					cfg.IdleTimeoutFor(c).String(), open[name],
				})
			}
			return output.Write(os.Stdout, []protocol.ResultSet{rs}, output.Options{Format: format})
		},
	}
	outputFlag(cmd, &formatFlag)
	return cmd
}

func server(c *config.Connection) any {
	if c.DSN != "" {
		return "(dsn)"
	}
	if c.Port != 0 {
		return c.Host + ":" + strconv.Itoa(c.Port)
	}
	return c.Host
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func cols(names ...string) []protocol.Column {
	c := make([]protocol.Column, len(names))
	for i, n := range names {
		c[i] = protocol.Column{Name: n}
	}
	return c
}

func newConnShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "show NAME",
		Short:             "Show a connection definition (password masked)",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeFirstConnName,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			c, err := cfg.Get(args[0])
			if err != nil {
				return err
			}
			masked := *c
			if masked.Password != "" {
				masked.Password = "********"
			}
			if masked.DSN != "" {
				masked.DSN = "(set, hidden)"
			}
			b, _ := json.MarshalIndent(&masked, "", "  ")
			fmt.Println(string(b))
			return nil
		},
	}
}

func newConnRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "rm NAME...",
		Aliases:           []string{"remove", "delete"},
		Short:             "Remove connections (closing any open session)",
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: completeConnNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			for _, name := range args {
				if _, err := cfg.Get(name); err != nil {
					return err
				}
			}
			for _, name := range args {
				delete(cfg.Connections, name)
			}
			if err := cfg.Save(); err != nil {
				return err
			}
			if cl, err := newClient(cfg); err == nil {
				for _, name := range args {
					_, _ = cl.DoIfRunning(&protocol.Request{Op: protocol.OpDisconnect, Conn: name})
				}
			}
			fmt.Fprintf(os.Stderr, "removed %s\n", strings.Join(args, ", "))
			return nil
		},
	}
}

func newConnTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "test NAME",
		Short:             "Open (or verify) the session for a connection",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeFirstConnName,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return testConn(cfg, args[0])
		},
	}
}

func testConn(cfg *config.File, name string) error {
	cl, err := newClient(cfg)
	if err != nil {
		return err
	}
	start := time.Now()
	res, err := cl.Query(cfg, name, "", client.QueryOptions{})
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	how := "session already open"
	if res.Connected {
		how = "connected"
	}
	fmt.Fprintf(os.Stderr, "%s: ok (%s, %v)\n", name, how, time.Since(start).Round(time.Millisecond))
	return nil
}
