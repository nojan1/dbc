// Package client talks to the background daemon, spawning it when needed.
package client

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"time"

	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/driver"
	"github.com/nojan1/dbc/internal/platform"
	"github.com/nojan1/dbc/internal/protocol"
)

// Client sends requests to the daemon.
type Client struct {
	Dir string
	// IdleTimeout is passed to a daemon spawned by this client.
	IdleTimeout time.Duration
}

// New returns a client for the user's runtime directory.
func New(idle time.Duration) (*Client, error) {
	dir, err := protocol.RuntimeDir()
	if err != nil {
		return nil, err
	}
	return &Client{Dir: dir, IdleTimeout: idle}, nil
}

// ErrNotRunning is returned by DoIfRunning when no daemon is running.
var ErrNotRunning = errors.New("daemon is not running")

func (c *Client) dial() (net.Conn, error) {
	return net.DialTimeout("unix", protocol.SocketPath(c.Dir), 2*time.Second)
}

// roundTrip sends one request. Cancelling ctx closes the socket, which makes
// the daemon cancel the work.
func roundTrip(ctx context.Context, conn net.Conn, req *protocol.Request) (*protocol.Response, error) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req.Version = protocol.Version
	if err := protocol.Write(conn, req); err != nil {
		return nil, err
	}
	var resp protocol.Response
	if err := protocol.Read(conn, &resp); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("reading daemon response: %w", err)
	}
	return &resp, nil
}

// DoIfRunning sends a request only if a daemon is already running.
func (c *Client) DoIfRunning(req *protocol.Request) (*protocol.Response, error) {
	conn, err := c.dial()
	if err != nil {
		return nil, ErrNotRunning
	}
	return roundTrip(context.Background(), conn, req)
}

// Do sends a request, starting the daemon if necessary. A daemon speaking an
// older protocol (e.g. left running across an upgrade) is replaced.
func (c *Client) Do(req *protocol.Request) (*protocol.Response, error) {
	return c.DoContext(context.Background(), req)
}

// DoContext is Do with cancellation.
func (c *Client) DoContext(ctx context.Context, req *protocol.Request) (*protocol.Response, error) {
	for attempt := 0; ; attempt++ {
		conn, err := c.ensure()
		if err != nil {
			return nil, err
		}
		resp, err := roundTrip(ctx, conn, req)
		if err != nil {
			return nil, err
		}
		if resp.Version != protocol.Version && attempt == 0 {
			if err := c.replace(); err != nil {
				return nil, err
			}
			continue
		}
		return resp, nil
	}
}

func (c *Client) ensure() (net.Conn, error) {
	if conn, err := c.dial(); err == nil {
		return conn, nil
	}
	if err := c.spawn(); err != nil {
		return nil, fmt.Errorf("starting daemon: %w", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	wait := 5 * time.Millisecond
	for {
		conn, err := c.dial()
		if err == nil {
			return conn, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("daemon did not start (see %s): %w", protocol.LogPath(c.Dir), err)
		}
		time.Sleep(wait)
		if wait < 100*time.Millisecond {
			wait *= 2
		}
	}
}

// replace shuts down a running daemon and waits for its socket to go away.
func (c *Client) replace() error {
	_, _ = c.DoIfRunning(&protocol.Request{Op: protocol.OpShutdown})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := c.dial()
		if err != nil {
			return nil
		}
		conn.Close()
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("old daemon did not shut down")
}

func (c *Client) spawn() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := protocol.LogPath(c.Dir)
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 1<<20 {
		_ = os.Rename(logPath, logPath+".old")
	}
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer devnull.Close()

	cmd := exec.Command(exe, "daemon", "run", "--idle-timeout", c.IdleTimeout.String())
	cmd.Env = append(os.Environ(), "DBC_RUNTIME_DIR="+c.Dir)
	cmd.Dir = os.TempDir()
	cmd.Stdin = devnull
	cmd.Stdout = logf
	cmd.Stderr = logf
	// Detach from the terminal's session so Ctrl-C or closing the shell
	// does not take the daemon down.
	platform.Detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// QueryOptions controls a query.
type QueryOptions struct {
	Timeout time.Duration
	// NoDaemon runs the query in-process on a fresh connection.
	NoDaemon bool
}

// Query runs SQL on a named connection via the daemon. An empty SQL string
// only verifies the connection.
func (c *Client) Query(cfg *config.File, name, query string, opts QueryOptions) (*protocol.Result, error) {
	return c.QueryContext(context.Background(), cfg, name, query, opts)
}

// QueryContext is Query with cancellation (cancelling stops the query).
func (c *Client) QueryContext(ctx context.Context, cfg *config.File, name, query string, opts QueryOptions) (*protocol.Result, error) {
	conn, err := cfg.Get(name)
	if err != nil {
		return nil, err
	}
	if opts.NoDaemon {
		return queryDirect(ctx, conn, query, opts.Timeout)
	}
	resp, err := c.sessionRequest(ctx, cfg, name, &protocol.Request{
		Op:      protocol.OpQuery,
		SQL:     query,
		Timeout: opts.Timeout,
	})
	if err != nil {
		return nil, err
	}
	return resp.Result, nil
}

// Catalog returns the (cached, unless refresh) catalog of a connection.
func (c *Client) Catalog(ctx context.Context, cfg *config.File, name string, refresh bool) (*protocol.Catalog, error) {
	resp, err := c.sessionRequest(ctx, cfg, name, &protocol.Request{Op: protocol.OpCatalog, Refresh: refresh})
	if err != nil {
		return nil, err
	}
	return resp.Catalog, nil
}

// ErrNeedsLogin is returned by CatalogQuiet when opening the session would
// require running a password command.
var ErrNeedsLogin = errors.New("session not open and password_cmd would have to run")

// CatalogQuiet is Catalog for non-interactive contexts such as shell
// completion: it never runs a password command (which might prompt).
func (c *Client) CatalogQuiet(ctx context.Context, cfg *config.File, name string) (*protocol.Catalog, error) {
	conn, err := cfg.Get(name)
	if err != nil {
		return nil, err
	}
	if conn.PasswordCmd != "" && conn.DSN == "" {
		resp, err := c.DoContext(ctx, &protocol.Request{
			Op: protocol.OpCatalog, Conn: name, Driver: conn.Driver,
			Fingerprint: conn.Fingerprint(), IdleTimeout: cfg.IdleTimeoutFor(conn),
		})
		if err != nil {
			return nil, err
		}
		if resp.Code == protocol.CodeNeedDSN {
			return nil, ErrNeedsLogin
		}
		if resp.Code != "" {
			return nil, errors.New(resp.Error)
		}
		return resp.Catalog, nil
	}
	return c.Catalog(ctx, cfg, name, false)
}

// sessionRequest sends a request that operates on a named connection's
// session, supplying the DSN if the daemon asks for it.
func (c *Client) sessionRequest(ctx context.Context, cfg *config.File, name string, req *protocol.Request) (*protocol.Response, error) {
	conn, err := cfg.Get(name)
	if err != nil {
		return nil, err
	}
	req.Conn = name
	req.Driver = conn.Driver
	req.Fingerprint = conn.Fingerprint()
	req.IdleTimeout = cfg.IdleTimeoutFor(conn)
	resp, err := c.DoContext(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Code == protocol.CodeNeedDSN {
		// The daemon has no session yet: resolve credentials here (where a
		// password command can prompt on the terminal) and send them once.
		if req.DSN, err = driver.DSN(conn); err != nil {
			return nil, err
		}
		if resp, err = c.DoContext(ctx, req); err != nil {
			return nil, err
		}
	}
	if resp.Code != "" {
		if resp.Error == "" {
			resp.Error = resp.Code
		}
		return nil, errors.New(resp.Error)
	}
	return resp, nil
}

func queryDirect(ctx context.Context, c *config.Connection, query string, timeout time.Duration) (*protocol.Result, error) {
	drv, err := driver.Get(c.Driver)
	if err != nil {
		return nil, err
	}
	dsn, err := driver.DSN(c)
	if err != nil {
		return nil, err
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	db, err := sql.Open(drv.SQLDriverName(), dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if query == "" {
		return &protocol.Result{Sets: []protocol.ResultSet{}, Connected: true}, conn.PingContext(ctx)
	}
	res, err := drv.Execute(ctx, conn, query)
	if res != nil {
		res.Connected = true
	}
	return res, err
}
