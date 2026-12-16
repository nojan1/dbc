package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/nojan1/dbc/internal/client"
	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/daemon"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/protocol"
)

func newStatusCmd() *cobra.Command {
	var formatFlag string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the daemon and its open sessions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			format, err := resolveFormat(formatFlag, cfg)
			if err != nil {
				return err
			}
			cl, err := newClient(cfg)
			if err != nil {
				return err
			}
			resp, err := cl.DoIfRunning(&protocol.Request{Op: protocol.OpStatus})
			if errors.Is(err, client.ErrNotRunning) {
				fmt.Fprintln(os.Stderr, "daemon is not running")
				return nil
			}
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return errors.New(resp.Error)
			}
			st := resp.Status
			now := time.Now()
			fmt.Fprintf(os.Stderr, "daemon pid %d, up %v, exits after %v idle with no sessions\n",
				st.PID, now.Sub(st.Started).Round(time.Second), st.IdleTimeout)
			rs := protocol.ResultSet{Columns: cols("name", "driver", "connected_for", "idle_for", "closes_in", "queries", "busy")}
			for _, c := range st.Connections {
				idle := now.Sub(c.LastUsed)
				var connectedFor any
				if !c.Opened.IsZero() {
					connectedFor = now.Sub(c.Opened).Round(time.Second).String()
				}
				closesIn := c.IdleTimeout - idle
				if closesIn < 0 || c.Busy {
					closesIn = 0
				}
				rs.Rows = append(rs.Rows, []any{
					c.Name, c.Driver, connectedFor,
					idle.Round(time.Second).String(), closesIn.Round(time.Second).String(),
					json.Number(strconv.FormatInt(c.Queries, 10)), c.Busy,
				})
			}
			return output.Write(os.Stdout, []protocol.ResultSet{rs}, output.Options{Format: format})
		},
	}
	outputFlag(cmd, &formatFlag)
	return cmd
}

func newDisconnectCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:               "disconnect [NAME...]",
		Short:             "Close open sessions in the daemon",
		ValidArgsFunction: completeConnNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !all && len(args) == 0 {
				return errors.New("name a connection or pass --all")
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			cl, err := newClient(cfg)
			if err != nil {
				return err
			}
			reqs := []*protocol.Request{{Op: protocol.OpDisconnect, All: true}}
			if !all {
				reqs = reqs[:0]
				for _, n := range args {
					reqs = append(reqs, &protocol.Request{Op: protocol.OpDisconnect, Conn: n})
				}
			}
			var closed []string
			for _, req := range reqs {
				resp, err := cl.DoIfRunning(req)
				if errors.Is(err, client.ErrNotRunning) {
					fmt.Fprintln(os.Stderr, "daemon is not running")
					return nil
				}
				if err != nil {
					return err
				}
				closed = append(closed, resp.Closed...)
			}
			if len(closed) == 0 {
				fmt.Fprintln(os.Stderr, "no matching open sessions")
			}
			for _, n := range closed {
				fmt.Fprintf(os.Stderr, "closed %s\n", n)
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "close every session")
	return cmd
}

func newDaemonCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Control the background daemon (normally started automatically)",
	}

	var idle time.Duration
	run := &cobra.Command{
		Use:   "run",
		Short: "Run the daemon in the foreground",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if idle <= 0 {
				cfg, err := config.Load()
				if err != nil {
					return err
				}
				idle = cfg.DefaultIdleTimeout()
			}
			dir, err := protocol.RuntimeDir()
			if err != nil {
				return err
			}
			srv := daemon.New(idle, log.New(os.Stderr, "", log.LstdFlags))
			return srv.Run(dir)
		},
	}
	run.Flags().DurationVar(&idle, "idle-timeout", 0, "exit after this long with no sessions and no requests (default: config)")

	start := &cobra.Command{
		Use:   "start",
		Short: "Start the daemon if it is not running",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			cl, err := newClient(cfg)
			if err != nil {
				return err
			}
			_, err = cl.Do(&protocol.Request{Op: protocol.OpPing})
			return err
		},
	}

	stop := &cobra.Command{
		Use:   "stop",
		Short: "Close all sessions and stop the daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := protocol.RuntimeDir()
			if err != nil {
				return err
			}
			cl := &client.Client{Dir: dir}
			if _, err := cl.DoIfRunning(&protocol.Request{Op: protocol.OpShutdown}); errors.Is(err, client.ErrNotRunning) {
				fmt.Fprintln(os.Stderr, "daemon is not running")
				return nil
			} else if err != nil {
				return err
			}
			fmt.Fprintln(os.Stderr, "daemon stopped")
			return nil
		},
	}

	logs := &cobra.Command{
		Use:   "log",
		Short: "Print the path of the daemon log",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := protocol.RuntimeDir()
			if err != nil {
				return err
			}
			fmt.Println(protocol.LogPath(dir))
			return nil
		},
	}
	cmd.AddCommand(run, start, stop, logs)
	return cmd
}

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show or change global settings",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "path",
		Short: "Print the config file path",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := config.Path()
			if err == nil {
				fmt.Println(p)
			}
			return err
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "get",
		Short: "Show global settings",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			out := cfg.Settings.Output
			if out == "" {
				out = output.Table + " (default)"
			}
			fmt.Printf("idle_timeout  %v\noutput        %s\n", cfg.DefaultIdleTimeout(), out)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:       "set KEY VALUE",
		Short:     "Set a global setting: idle_timeout (e.g. 30m) or output (table|plain|csv|json|formatstring:TEMPLATE)",
		Args:      cobra.ExactArgs(2),
		ValidArgs: []string{"idle_timeout", "output"},
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			switch args[0] {
			case "idle_timeout", "idle-timeout":
				d, err := time.ParseDuration(args[1])
				if err != nil || d <= 0 {
					return fmt.Errorf("invalid duration %q", args[1])
				}
				cfg.Settings.IdleTimeout = config.Duration(d)
			case "output":
				if err := output.Validate(args[1]); err != nil {
					return err
				}
				cfg.Settings.Output = args[1]
			default:
				return fmt.Errorf("unknown setting %q (idle_timeout, output)", args[0])
			}
			return cfg.Save()
		},
	})
	return cmd
}
