// Package daemon implements the background process that keeps database
// sessions open between CLI invocations.
//
// One daemon per user serves every named connection. Each named connection
// maps to exactly one database session (a single *sql.Conn), so session state
// such as temp tables, SET options, USE, or an open transaction survives
// between calls. Requests on the same connection are serialized.
//
// A session is closed once it has been idle for its idle timeout. The daemon
// exits once it has no sessions and has seen no requests for its own idle
// timeout.
package daemon

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"sync"
	"syscall"
	"time"

	dbdriver "github.com/nojan1/dbc/internal/driver"
	"github.com/nojan1/dbc/internal/platform"
	"github.com/nojan1/dbc/internal/protocol"
)

type session struct {
	name        string
	driver      dbdriver.Driver
	fingerprint string
	dsn         string
	idleTimeout time.Duration

	mu      sync.Mutex // held while the session is in use
	db      *sql.DB
	conn    *sql.Conn
	closed  bool
	catalog *protocol.Catalog // cached; reset on reconnect and schema changes

	// guarded by Server.mu
	opened   time.Time
	lastUsed time.Time
	busy     bool
	queries  int64
}

// Server is the daemon.
type Server struct {
	IdleTimeout time.Duration
	// TickInterval controls how often idle sessions are reaped.
	TickInterval time.Duration
	Logger       *log.Logger

	mu           sync.Mutex
	sessions     map[string]*session
	inflight     int
	lastActivity time.Time
	started      time.Time
	done         chan struct{}
	stopOnce     sync.Once
}

// New creates a server.
func New(idle time.Duration, logger *log.Logger) *Server {
	if logger == nil {
		logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	return &Server{
		IdleTimeout:  idle,
		TickInterval: time.Second,
		Logger:       logger,
		sessions:     map[string]*session{},
		done:         make(chan struct{}),
	}
}

// Run takes the daemon lock, listens on the socket in dir and serves until
// idle, told to shut down, or signalled. If another daemon holds the lock, Run
// returns nil immediately.
func (s *Server) Run(dir string) error {
	lock, err := os.OpenFile(protocol.LockPath(dir), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := platform.TryLock(lock); err != nil {
		if errors.Is(err, platform.ErrLocked) {
			s.Logger.Printf("another daemon is already running")
			return nil
		}
		return fmt.Errorf("lock: %w", err)
	}

	sock := protocol.SocketPath(dir)
	_ = os.Remove(sock) // stale socket from a crashed daemon; we hold the lock
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := platform.RestrictFile(sock); err != nil {
		ln.Close()
		return err
	}
	defer os.Remove(sock)

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	go func() {
		select {
		case sig := <-sigs:
			s.Logger.Printf("received %v, shutting down", sig)
			s.Stop()
		case <-s.done:
		}
	}()

	s.Logger.Printf("daemon started (pid %d, idle timeout %v)", os.Getpid(), s.IdleTimeout)
	return s.Serve(ln)
}

// Serve accepts requests on ln until the server stops.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	s.started = time.Now()
	s.lastActivity = s.started
	s.mu.Unlock()

	go s.janitor()
	go func() {
		<-s.done
		ln.Close()
	}()

	var wg sync.WaitGroup
	for {
		c, err := ln.Accept()
		if err != nil {
			select {
			case <-s.done:
				wg.Wait()
				s.closeAll()
				s.Logger.Printf("daemon stopped")
				return nil
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			s.Stop()
			wg.Wait()
			s.closeAll()
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handleConn(c)
		}()
	}
}

// Stop makes Serve return after in-flight requests finish.
func (s *Server) Stop() {
	s.stopOnce.Do(func() { close(s.done) })
}

// Done is closed when the server is stopping.
func (s *Server) Done() <-chan struct{} { return s.done }

func (s *Server) handleConn(c net.Conn) {
	defer c.Close()
	var req protocol.Request
	if err := protocol.Read(c, &req); err != nil {
		return
	}

	s.mu.Lock()
	s.inflight++
	s.lastActivity = time.Now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inflight--
		s.lastActivity = time.Now()
		s.mu.Unlock()
	}()

	// Cancel the work if the client goes away (e.g. Ctrl-C on the CLI).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		buf := make([]byte, 1)
		_, _ = c.Read(buf)
		cancel()
	}()

	resp := s.handle(ctx, &req)
	resp.Version = protocol.Version
	_ = protocol.Write(c, resp)
}

func (s *Server) handle(ctx context.Context, req *protocol.Request) *protocol.Response {
	if req.Version != protocol.Version && req.Op != protocol.OpPing && req.Op != protocol.OpShutdown {
		return errResp(fmt.Errorf("protocol version mismatch (client %d, daemon %d)", req.Version, protocol.Version))
	}
	switch req.Op {
	case protocol.OpPing:
		return &protocol.Response{}
	case protocol.OpQuery:
		return s.query(ctx, req)
	case protocol.OpCatalog:
		return s.catalog(ctx, req)
	case protocol.OpStatus:
		return &protocol.Response{Status: s.status()}
	case protocol.OpDisconnect:
		return &protocol.Response{Closed: s.disconnect(req.Conn, req.All)}
	case protocol.OpShutdown:
		s.Logger.Printf("shutdown requested")
		s.Stop()
		return &protocol.Response{}
	default:
		return errResp(fmt.Errorf("unknown op %q", req.Op))
	}
}

func errResp(err error) *protocol.Response {
	return &protocol.Response{Code: protocol.CodeError, Error: err.Error()}
}

// acquire returns the locked session for the request, creating it if the
// request carries a DSN. It returns (nil, nil) if a DSN is needed.
func (s *Server) acquire(req *protocol.Request) (*session, error) {
	for {
		s.mu.Lock()
		sess := s.sessions[req.Conn]
		if sess != nil && sess.fingerprint != req.Fingerprint {
			// The definition changed: drop the old session.
			delete(s.sessions, req.Conn)
			s.Logger.Printf("[%s] definition changed, closing session", req.Conn)
			go sess.close()
			sess = nil
		}
		if sess == nil {
			if req.DSN == "" {
				s.mu.Unlock()
				return nil, nil
			}
			drv, err := dbdriver.Get(req.Driver)
			if err != nil {
				s.mu.Unlock()
				return nil, err
			}
			sess = &session{
				name:        req.Conn,
				driver:      drv,
				fingerprint: req.Fingerprint,
				dsn:         req.DSN,
				idleTimeout: req.IdleTimeout,
				lastUsed:    time.Now(),
			}
			if sess.idleTimeout <= 0 {
				sess.idleTimeout = s.IdleTimeout
			}
			s.sessions[req.Conn] = sess
		}
		if req.IdleTimeout > 0 {
			sess.idleTimeout = req.IdleTimeout
		}
		sess.busy = true
		s.mu.Unlock()

		sess.mu.Lock()
		if !sess.closed {
			return sess, nil
		}
		// Closed while we waited (idle reaping / disconnect); start over.
		sess.mu.Unlock()
	}
}

func (s *Server) release(sess *session, ok bool) {
	s.mu.Lock()
	sess.lastUsed = time.Now()
	sess.busy = false
	if ok {
		sess.queries++
	} else if sess.conn == nil && s.sessions[sess.name] == sess {
		// Never managed to connect; forget it so the next call re-resolves
		// the DSN (e.g. a corrected password).
		delete(s.sessions, sess.name)
		sess.closed = true
	}
	s.mu.Unlock()
	sess.mu.Unlock()
}

func (s *Server) query(ctx context.Context, req *protocol.Request) *protocol.Response {
	var res *protocol.Result
	resp := s.withSession(ctx, req, func(ctx context.Context, sess *session) (err error) {
		if req.SQL == "" {
			return sess.conn.PingContext(ctx)
		}
		res, err = sess.driver.Execute(ctx, sess.conn, req.SQL)
		if err == nil && touchesSchema(req.SQL) {
			sess.catalog = nil // DDL or USE: cached catalog is stale
		}
		return err
	})
	if resp.Code != "" {
		return resp
	}
	if res == nil {
		res = &protocol.Result{Sets: []protocol.ResultSet{}}
	}
	res.Connected = resp.Result != nil && resp.Result.Connected
	resp.Result = res
	return resp
}

func (s *Server) catalog(ctx context.Context, req *protocol.Request) *protocol.Response {
	var cat *protocol.Catalog
	resp := s.withSession(ctx, req, func(ctx context.Context, sess *session) error {
		if sess.catalog == nil || req.Refresh {
			c, err := sess.driver.Catalog(ctx, sess.conn)
			if err != nil {
				return err
			}
			sess.catalog = c
		}
		cat = sess.catalog
		return nil
	})
	if resp.Code == "" {
		resp.Result = nil
		resp.Catalog = cat
	}
	return resp
}

// withSession runs fn on the request's session, opening it if needed and
// reconnecting once if the connection turns out to be dead.
func (s *Server) withSession(ctx context.Context, req *protocol.Request, fn func(context.Context, *session) error) *protocol.Response {
	sess, err := s.acquire(req)
	if err != nil {
		return errResp(err)
	}
	if sess == nil {
		return &protocol.Response{Code: protocol.CodeNeedDSN}
	}

	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	connected := false
	for attempt := 0; ; attempt++ {
		if sess.conn == nil {
			if err = sess.open(ctx); err != nil {
				break
			}
			connected = true
			s.mu.Lock()
			sess.opened = time.Now()
			s.mu.Unlock()
			s.Logger.Printf("[%s] connected", sess.name)
		}
		err = fn(ctx, sess)
		// ErrBadConn means the request never reached the server, so it is
		// safe to reconnect and retry once (e.g. after a network blip or a
		// server-side idle disconnect).
		if errors.Is(err, driver.ErrBadConn) && attempt == 0 {
			s.Logger.Printf("[%s] connection lost, reconnecting", sess.name)
			sess.closeConn()
			continue
		}
		break
	}
	s.release(sess, err == nil)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("timed out after %v", req.Timeout)
		}
		return errResp(err)
	}
	return &protocol.Response{Result: &protocol.Result{Connected: connected}}
}

var schemaChangeRe = regexp.MustCompile(`(?i)\b(CREATE|ALTER|DROP|USE|RENAME|sp_rename|SEARCH_PATH)\b`)

func touchesSchema(sql string) bool { return schemaChangeRe.MatchString(sql) }

func (sess *session) open(ctx context.Context) error {
	db, err := dbdriver.Open(sess.driver, sess.dsn)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err == nil {
		err = conn.PingContext(ctx)
	}
	if err != nil {
		if conn != nil {
			conn.Close()
		}
		db.Close()
		return err
	}
	sess.db, sess.conn = db, conn
	return nil
}

// closeConn closes the database session. Caller holds sess.mu.
func (sess *session) closeConn() {
	sess.catalog = nil
	if sess.conn != nil {
		_ = sess.conn.Close()
		sess.conn = nil
	}
	if sess.db != nil {
		_ = sess.db.Close()
		sess.db = nil
	}
}

// close waits for in-flight use to finish, then closes the session.
func (sess *session) close() {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.closed = true
	sess.closeConn()
}

func (s *Server) disconnect(name string, all bool) []string {
	s.mu.Lock()
	var victims []*session
	for n, sess := range s.sessions {
		if all || n == name {
			victims = append(victims, sess)
			delete(s.sessions, n)
		}
	}
	s.mu.Unlock()
	names := make([]string, 0, len(victims))
	for _, sess := range victims {
		sess.close()
		s.Logger.Printf("[%s] disconnected", sess.name)
		names = append(names, sess.name)
	}
	sort.Strings(names)
	return names
}

func (s *Server) closeAll() { s.disconnect("", true) }

func (s *Server) status() *protocol.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &protocol.Status{
		PID:         os.Getpid(),
		Started:     s.started,
		IdleTimeout: s.IdleTimeout,
		Connections: []protocol.ConnStatus{},
	}
	for _, sess := range s.sessions {
		st.Connections = append(st.Connections, protocol.ConnStatus{
			Name:        sess.name,
			Driver:      sess.driver.Name(),
			Opened:      sess.opened,
			LastUsed:    sess.lastUsed,
			IdleTimeout: sess.idleTimeout,
			Busy:        sess.busy,
			Queries:     sess.queries,
		})
	}
	sort.Slice(st.Connections, func(i, j int) bool { return st.Connections[i].Name < st.Connections[j].Name })
	return st
}

// janitor closes idle sessions and stops the daemon once nothing is left.
func (s *Server) janitor() {
	t := time.NewTicker(s.TickInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		now := time.Now()
		var idle []*session
		s.mu.Lock()
		for name, sess := range s.sessions {
			if !sess.busy && now.Sub(sess.lastUsed) >= sess.idleTimeout {
				idle = append(idle, sess)
				delete(s.sessions, name)
			}
		}
		exit := len(s.sessions) == 0 && len(idle) == 0 && s.inflight == 0 &&
			now.Sub(s.lastActivity) >= s.IdleTimeout
		s.mu.Unlock()

		for _, sess := range idle {
			sess.close()
			s.Logger.Printf("[%s] idle for %v, disconnected", sess.name, sess.idleTimeout)
		}
		if exit {
			s.Logger.Printf("idle for %v with no connections, exiting", s.IdleTimeout)
			s.Stop()
			return
		}
	}
}
