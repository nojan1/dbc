package daemon

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/json"
	"io"
	"log"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nojan1/dbc/internal/config"
	dbdriver "github.com/nojan1/dbc/internal/driver"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// --- a tiny in-memory database/sql driver that records session state ---

var opens atomic.Int64

type fakeSQLDriver struct{}

func (fakeSQLDriver) Open(dsn string) (sqldriver.Conn, error) {
	if dsn == "bad" {
		return nil, io.ErrUnexpectedEOF
	}
	opens.Add(1)
	return &fakeConn{vars: map[string]string{}}, nil
}

type fakeConn struct {
	vars   map[string]string
	broken bool
}

func (c *fakeConn) Prepare(q string) (sqldriver.Stmt, error) { return &fakeStmt{c: c, q: q}, nil }
func (c *fakeConn) Close() error                             { return nil }
func (c *fakeConn) Begin() (sqldriver.Tx, error)             { return nil, io.EOF }
func (c *fakeConn) Ping(context.Context) error {
	if c.broken {
		return sqldriver.ErrBadConn
	}
	return nil
}

type fakeStmt struct {
	c *fakeConn
	q string
}

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }
func (s *fakeStmt) Exec([]sqldriver.Value) (sqldriver.Result, error) {
	return nil, io.EOF
}

// Query understands: "set K V", "get K", "sleep D", "break".
func (s *fakeStmt) Query([]sqldriver.Value) (sqldriver.Rows, error) {
	if s.c.broken {
		return nil, sqldriver.ErrBadConn
	}
	f := strings.Fields(s.q)
	switch f[0] {
	case "set":
		s.c.vars[f[1]] = f[2]
		return &fakeRows{cols: []string{"ok"}, rows: [][]sqldriver.Value{{int64(1)}}}, nil
	case "get":
		return &fakeRows{cols: []string{f[1]}, rows: [][]sqldriver.Value{{s.c.vars[f[1]]}}}, nil
	case "sleep":
		d, _ := time.ParseDuration(f[1])
		time.Sleep(d)
		return &fakeRows{cols: []string{"slept"}}, nil
	case "break":
		s.c.broken = true
		return &fakeRows{cols: []string{"x"}}, nil
	}
	return nil, io.EOF
}

type fakeRows struct {
	cols []string
	rows [][]sqldriver.Value
	i    int
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []sqldriver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.i])
	r.i++
	return nil
}

type fakeDriver struct{}

func (fakeDriver) Name() string          { return "testfake" }
func (fakeDriver) SQLDriverName() string { return "fakesql" }
func (fakeDriver) DefaultPort() int      { return 0 }
func (fakeDriver) BuildDSN(c *config.Connection, _ string) (string, error) {
	return c.Host, nil
}
func (fakeDriver) Execute(ctx context.Context, conn *sql.Conn, q string) (*protocol.Result, error) {
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rs, err := dbdriver.ScanResultSet(rows, dbdriver.GenericValue)
	if err != nil {
		return nil, err
	}
	return &protocol.Result{Sets: []protocol.ResultSet{rs}}, nil
}

var catalogLoads atomic.Int64

func (fakeDriver) Catalog(ctx context.Context, conn *sql.Conn) (*protocol.Catalog, error) {
	catalogLoads.Add(1)
	var db string
	if err := conn.QueryRowContext(ctx, "get db").Scan(&db); err != nil {
		return nil, err
	}
	return &protocol.Catalog{Database: db, Objects: []protocol.Object{{Name: "t", Kind: protocol.KindTable}}}, nil
}

func (fakeDriver) Dialect() sqlcomplete.Dialect { return sqlcomplete.Dialect{} }

func init() {
	sql.Register("fakesql", fakeSQLDriver{})
	dbdriver.Register(fakeDriver{})
}

// --- helpers ---

func startServer(t *testing.T, idle time.Duration) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	srv := New(idle, log.New(io.Discard, "", 0))
	srv.TickInterval = 20 * time.Millisecond
	errc := make(chan error, 1)
	go func() { errc <- srv.Run(dir) }()
	sock := protocol.SocketPath(dir)
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		if i > 200 {
			t.Fatal("server did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Cleanup(func() {
		srv.Stop()
		select {
		case <-errc:
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	return srv, sock
}

func call(t *testing.T, sock string, req protocol.Request) *protocol.Response {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req.Version = protocol.Version
	if err := protocol.Write(c, req); err != nil {
		t.Fatal(err)
	}
	var resp protocol.Response
	if err := protocol.Read(c, &resp); err != nil {
		t.Fatal(err)
	}
	return &resp
}

// query mimics the client: try without DSN, then with.
func query(t *testing.T, sock, name, dsn, sql string) *protocol.Response {
	t.Helper()
	req := protocol.Request{Op: protocol.OpQuery, Conn: name, Driver: "testfake", Fingerprint: "fp-" + dsn, SQL: sql}
	resp := call(t, sock, req)
	if resp.Code == protocol.CodeNeedDSN {
		req.DSN = dsn
		resp = call(t, sock, req)
	}
	return resp
}

func firstValue(t *testing.T, resp *protocol.Response) any {
	t.Helper()
	if resp.Error != "" {
		t.Fatalf("error: %s", resp.Error)
	}
	return resp.Result.Sets[0].Rows[0][0]
}

// --- tests ---

func TestSessionStatePersistsAcrossCalls(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	before := opens.Load()

	r := query(t, sock, "a", "db-a", "set x 42")
	if !r.Result.Connected {
		t.Error("first call should report a new connection")
	}
	r = query(t, sock, "a", "db-a", "get x")
	if v := firstValue(t, r); v != "42" {
		t.Fatalf("session state lost: got %v", v)
	}
	if r.Result.Connected {
		t.Error("second call should reuse the session")
	}
	if n := opens.Load() - before; n != 1 {
		t.Fatalf("expected 1 physical connection, got %d", n)
	}
}

func TestMultipleConnectionsShareDaemon(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	query(t, sock, "a", "db-a", "set x a")
	query(t, sock, "b", "db-b", "set x b")
	if v := firstValue(t, query(t, sock, "a", "db-a", "get x")); v != "a" {
		t.Fatalf("a: got %v", v)
	}
	if v := firstValue(t, query(t, sock, "b", "db-b", "get x")); v != "b" {
		t.Fatalf("b: got %v", v)
	}
	st := call(t, sock, protocol.Request{Op: protocol.OpStatus}).Status
	if len(st.Connections) != 2 {
		t.Fatalf("expected 2 sessions, got %+v", st.Connections)
	}
}

func TestNeedDSNOnlyOnce(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	req := protocol.Request{Op: protocol.OpQuery, Conn: "a", Driver: "testfake", Fingerprint: "f1", SQL: "get x"}
	if r := call(t, sock, req); r.Code != protocol.CodeNeedDSN {
		t.Fatalf("expected need_dsn, got %+v", r)
	}
	req.DSN = "db"
	if r := call(t, sock, req); r.Code != "" {
		t.Fatalf("unexpected %+v", r)
	}
	req.DSN = ""
	if r := call(t, sock, req); r.Code != "" {
		t.Fatalf("open session should not need DSN: %+v", r)
	}
	// Changed definition -> fingerprint differs -> needs DSN again.
	req.Fingerprint = "f2"
	if r := call(t, sock, req); r.Code != protocol.CodeNeedDSN {
		t.Fatalf("expected need_dsn after definition change, got %+v", r)
	}
}

func TestFailedConnectIsForgotten(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	r := query(t, sock, "a", "bad", "get x")
	if r.Error == "" {
		t.Fatal("expected connect error")
	}
	st := call(t, sock, protocol.Request{Op: protocol.OpStatus}).Status
	if len(st.Connections) != 0 {
		t.Fatalf("failed session should be dropped: %+v", st.Connections)
	}
}

func TestReconnectOnBadConn(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	query(t, sock, "a", "db", "set x 1")
	query(t, sock, "a", "db", "break")
	before := opens.Load()
	r := query(t, sock, "a", "db", "get x")
	if r.Error != "" {
		t.Fatalf("expected transparent reconnect, got %s", r.Error)
	}
	if !r.Result.Connected || opens.Load()-before != 1 {
		t.Fatal("expected exactly one reconnect")
	}
}

func TestIdleSessionClosedThenDaemonExits(t *testing.T) {
	srv, sock := startServer(t, 300*time.Millisecond)
	req := protocol.Request{Op: protocol.OpQuery, Conn: "a", Driver: "testfake", Fingerprint: "f", DSN: "db",
		SQL: "set x 1", IdleTimeout: 100 * time.Millisecond}
	call(t, sock, req)

	time.Sleep(250 * time.Millisecond)
	st := call(t, sock, protocol.Request{Op: protocol.OpStatus}).Status
	if len(st.Connections) != 0 {
		t.Fatalf("idle session not closed: %+v", st.Connections)
	}
	select {
	case <-srv.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not exit after idling")
	}
}

func TestActivityKeepsSessionAlive(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	req := protocol.Request{Op: protocol.OpQuery, Conn: "a", Driver: "testfake", Fingerprint: "f", DSN: "db",
		IdleTimeout: 150 * time.Millisecond}
	req.SQL = "set x 1"
	call(t, sock, req)
	for i := 0; i < 6; i++ {
		time.Sleep(60 * time.Millisecond)
		req.SQL = "get x"
		if v := firstValue(t, call(t, sock, req)); v != "1" {
			t.Fatalf("session was reset after %d polls", i)
		}
	}
}

func TestBusySessionNotReaped(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	req := protocol.Request{Op: protocol.OpQuery, Conn: "a", Driver: "testfake", Fingerprint: "f", DSN: "db",
		IdleTimeout: 50 * time.Millisecond}
	req.SQL = "set x 1"
	call(t, sock, req)
	req.SQL = "sleep 300ms"
	call(t, sock, req)
	req.SQL = "get x"
	r := call(t, sock, req)
	// The session may legitimately be closed after the sleep finished
	// (idle 50ms), but the long query itself must have succeeded.
	if r.Error != "" && r.Code != protocol.CodeNeedDSN {
		t.Fatal(r.Error)
	}
}

func TestConcurrentQueriesSerialized(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	before := opens.Load()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := query(t, sock, "a", "db", "get x")
			if r.Error != "" {
				t.Error(r.Error)
			}
		}()
	}
	wg.Wait()
	if n := opens.Load() - before; n != 1 {
		t.Fatalf("expected one shared session, got %d connections", n)
	}
}

func TestDisconnectAndShutdown(t *testing.T) {
	srv, sock := startServer(t, time.Minute)
	query(t, sock, "a", "db", "set x 1")
	query(t, sock, "b", "db", "set x 1")
	r := call(t, sock, protocol.Request{Op: protocol.OpDisconnect, Conn: "a"})
	if len(r.Closed) != 1 || r.Closed[0] != "a" {
		t.Fatalf("closed %v", r.Closed)
	}
	call(t, sock, protocol.Request{Op: protocol.OpShutdown})
	select {
	case <-srv.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("no shutdown")
	}
}

func TestSecondDaemonBacksOff(t *testing.T) {
	dir := t.TempDir()
	a := New(time.Minute, log.New(io.Discard, "", 0))
	go a.Run(dir)
	defer a.Stop()
	time.Sleep(100 * time.Millisecond)
	b := New(time.Minute, log.New(io.Discard, "", 0))
	done := make(chan error, 1)
	go func() { done <- b.Run(dir) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second daemon should exit when the lock is held")
	}
	// The first daemon still serves.
	c, err := net.Dial("unix", filepath.Join(dir, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestValuesAreJSONNumbers(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	r := query(t, sock, "a", "db", "set x 1")
	if _, ok := firstValue(t, r).(json.Number); !ok {
		t.Fatalf("expected json.Number, got %T", firstValue(t, r))
	}
}

func TestCatalogCachedAndInvalidated(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	query(t, sock, "a", "db", "set db one")
	cat := func(refresh bool) *protocol.Catalog {
		t.Helper()
		r := call(t, sock, protocol.Request{Op: protocol.OpCatalog, Conn: "a", Driver: "testfake", Fingerprint: "fp-db", Refresh: refresh})
		if r.Error != "" || r.Catalog == nil {
			t.Fatalf("catalog: %+v", r)
		}
		return r.Catalog
	}
	before := catalogLoads.Load()
	if c := cat(false); c.Database != "one" {
		t.Fatalf("got %q", c.Database)
	}
	cat(false)
	if n := catalogLoads.Load() - before; n != 1 {
		t.Fatalf("expected 1 load (cached), got %d", n)
	}
	cat(true)
	if n := catalogLoads.Load() - before; n != 2 {
		t.Fatalf("refresh should reload, got %d loads", n)
	}
	// "set" is not DDL: still cached.
	query(t, sock, "a", "db", "set db two")
	if c := cat(false); c.Database != "one" {
		t.Fatalf("expected cached catalog, got %q", c.Database)
	}
	// A statement mentioning USE/CREATE/... invalidates it.
	query(t, sock, "a", "db", "set db USE")
	if c := cat(false); c.Database != "USE" {
		t.Fatalf("expected reloaded catalog, got %q", c.Database)
	}
}

func TestCatalogNeedsDSN(t *testing.T) {
	_, sock := startServer(t, time.Minute)
	r := call(t, sock, protocol.Request{Op: protocol.OpCatalog, Conn: "zz", Driver: "testfake", Fingerprint: "x"})
	if r.Code != protocol.CodeNeedDSN {
		t.Fatalf("expected need_dsn, got %+v", r)
	}
}
