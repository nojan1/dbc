// Package protocol defines the messages exchanged between the CLI and the
// background daemon over a unix socket. Each socket connection carries exactly
// one JSON request followed by one JSON response.
package protocol

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/nojan1/dbc/internal/platform"
)

// Version is bumped whenever the wire format changes incompatibly. A client
// that finds a daemon with another version asks it to shut down and spawns a
// fresh one.
const Version = 3

// Ops
const (
	OpPing       = "ping"
	OpQuery      = "query"
	OpStatus     = "status"
	OpDisconnect = "disconnect"
	OpShutdown   = "shutdown"
	OpCatalog    = "catalog"
)

// Error codes
const (
	// CodeNeedDSN means the daemon has no open connection matching the
	// request's fingerprint, and the client must resend including the DSN.
	CodeNeedDSN = "need_dsn"
	CodeError   = "error"
)

type Request struct {
	Op      string `json:"op"`
	Version int    `json:"version"`

	// Query / disconnect
	Conn        string        `json:"conn,omitempty"`
	All         bool          `json:"all,omitempty"`
	Driver      string        `json:"driver,omitempty"`
	Fingerprint string        `json:"fingerprint,omitempty"`
	DSN         string        `json:"dsn,omitempty"`
	IdleTimeout time.Duration `json:"idle_timeout,omitempty"`
	SQL         string        `json:"sql,omitempty"`
	Timeout     time.Duration `json:"timeout,omitempty"`
	// Refresh forces the catalog to be reloaded instead of served from cache.
	Refresh bool `json:"refresh,omitempty"`
}

type Response struct {
	Version int    `json:"version"`
	Code    string `json:"code,omitempty"`
	Error   string `json:"error,omitempty"`

	Result  *Result  `json:"result,omitempty"`
	Status  *Status  `json:"status,omitempty"`
	Closed  []string `json:"closed,omitempty"`
	Catalog *Catalog `json:"catalog,omitempty"`
}

// Catalog describes the objects in the session's current database, used for
// completion and describing tables.
type Catalog struct {
	Database      string `json:"database"`
	DefaultSchema string `json:"default_schema,omitempty"`
	// SearchPath, when set, lists the schemas searched for unqualified
	// names in order (PostgreSQL's search_path).
	SearchPath []string  `json:"search_path,omitempty"`
	Databases  []string  `json:"databases,omitempty"`
	Schemas    []string  `json:"schemas,omitempty"`
	Objects    []Object  `json:"objects"`
	Loaded     time.Time `json:"loaded"`
}

// Object kinds
const (
	KindTable     = "table"
	KindView      = "view"
	KindProcedure = "procedure"
	KindFunction  = "function"
	// KindTableFunction is a table-valued function (usable in FROM).
	KindTableFunction = "table function"
)

type Object struct {
	Schema  string          `json:"schema,omitempty"`
	Name    string          `json:"name"`
	Kind    string          `json:"kind"`
	Columns []CatalogColumn `json:"columns,omitempty"`
}

type CatalogColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

// Result is the outcome of executing a batch of SQL.
type Result struct {
	Sets []ResultSet `json:"sets"`
	// Messages are informational (PRINT output, rows affected, ...), in the
	// order they were produced.
	Messages []Message `json:"messages,omitempty"`
	// Connected is set when the daemon had to open (or re-open) the connection
	// for this request.
	Connected bool `json:"connected,omitempty"`
}

type Message struct {
	Kind string `json:"kind"` // "notice", "rows_affected", "error"
	Text string `json:"text"`
	// After is the number of result sets emitted before this message, so
	// output can interleave messages with result sets.
	After int `json:"after"`
}

type Column struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

type ResultSet struct {
	Columns []Column `json:"columns"`
	// Rows hold JSON-compatible values: nil, bool, json.Number, string.
	Rows [][]any `json:"rows"`
}

// HasErrors reports whether any error messages were produced.
func (r *Result) HasErrors() bool {
	for _, m := range r.Messages {
		if m.Kind == "error" {
			return true
		}
	}
	return false
}

type Status struct {
	PID         int           `json:"pid"`
	Started     time.Time     `json:"started"`
	IdleTimeout time.Duration `json:"idle_timeout"`
	Connections []ConnStatus  `json:"connections"`
}

type ConnStatus struct {
	Name        string        `json:"name"`
	Driver      string        `json:"driver"`
	Opened      time.Time     `json:"opened"`
	LastUsed    time.Time     `json:"last_used"`
	IdleTimeout time.Duration `json:"idle_timeout"`
	Busy        bool          `json:"busy"`
	Queries     int64         `json:"queries"`
}

// RuntimeDir returns the private directory holding the socket, lock and log.
func RuntimeDir() (string, error) {
	var dir string
	if d := os.Getenv("DBC_RUNTIME_DIR"); d != "" {
		dir = d
	} else if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		dir = filepath.Join(d, "dbc")
	} else {
		dir = filepath.Join(os.TempDir(), platform.RuntimeDirName())
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// The socket hands out live database sessions; make sure nobody else
	// can reach it, even if the directory pre-existed.
	fi, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", fmt.Errorf("runtime dir %s is accessible by others: %w", dir, err)
		}
	}
	return dir, nil
}

func SocketPath(dir string) string { return filepath.Join(dir, "daemon.sock") }
func LockPath(dir string) string   { return filepath.Join(dir, "daemon.lock") }
func LogPath(dir string) string    { return filepath.Join(dir, "daemon.log") }

// Write sends a message as a single JSON document.
func Write(c net.Conn, v any) error {
	return json.NewEncoder(c).Encode(v)
}

// Read decodes a single JSON document, keeping numbers as json.Number.
func Read(c net.Conn, v any) error {
	dec := json.NewDecoder(c)
	dec.UseNumber()
	return dec.Decode(v)
}
