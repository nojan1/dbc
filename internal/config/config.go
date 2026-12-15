// Package config manages the named database connections stored on disk.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nojan1/dbc/internal/platform"
)

// DefaultIdleTimeout is used when neither the connection nor the global
// settings specify one.
const DefaultIdleTimeout = 15 * time.Minute

// Connection is a named database connection definition.
type Connection struct {
	Driver      string            `json:"driver"`
	Host        string            `json:"host,omitempty"`
	Port        int               `json:"port,omitempty"`
	User        string            `json:"user,omitempty"`
	Password    string            `json:"password,omitempty"`
	PasswordCmd string            `json:"password_cmd,omitempty"`
	Database    string            `json:"database,omitempty"`
	Params      map[string]string `json:"params,omitempty"`
	// DSN, when set, is passed to the driver verbatim and all other
	// connection fields (except Driver) are ignored.
	DSN         string   `json:"dsn,omitempty"`
	IdleTimeout Duration `json:"idle_timeout,omitempty"`
}

// Settings are global settings.
type Settings struct {
	// IdleTimeout is the default per-connection idle timeout, and also how
	// long the daemon lingers with no open connections before exiting.
	IdleTimeout Duration `json:"idle_timeout,omitempty"`
	// Output is the default output format.
	Output string `json:"output,omitempty"`
}

// File is the on-disk configuration.
type File struct {
	Settings    Settings               `json:"settings"`
	Connections map[string]*Connection `json:"connections"`

	path string
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidateName checks that a connection name is usable.
func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid connection name %q: use letters, digits, '_', '-' and '.'", name)
	}
	return nil
}

// Path returns the location of the configuration file.
func Path() (string, error) {
	if p := os.Getenv("DBC_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "dbc", "config.json"), nil
}

// Load reads the configuration file. A missing file yields an empty config.
func Load() (*File, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	f := &File{Connections: map[string]*Connection{}, path: p}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if f.Connections == nil {
		f.Connections = map[string]*Connection{}
	}
	return f, nil
}

// Save writes the configuration atomically with 0600 permissions, as it may
// contain passwords.
func (f *File) Save() error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}

// Get returns the named connection.
func (f *File) Get(name string) (*Connection, error) {
	c, ok := f.Connections[name]
	if !ok {
		return nil, fmt.Errorf("no connection named %q (see 'dbc conn list')", name)
	}
	return c, nil
}

// Names returns the connection names in sorted order.
func (f *File) Names() []string {
	names := make([]string, 0, len(f.Connections))
	for n := range f.Connections {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// IdleTimeoutFor returns the effective idle timeout for a connection.
func (f *File) IdleTimeoutFor(c *Connection) time.Duration {
	if c != nil && c.IdleTimeout > 0 {
		return time.Duration(c.IdleTimeout)
	}
	return f.DefaultIdleTimeout()
}

// DefaultIdleTimeout returns the global idle timeout.
func (f *File) DefaultIdleTimeout() time.Duration {
	if f.Settings.IdleTimeout > 0 {
		return time.Duration(f.Settings.IdleTimeout)
	}
	return DefaultIdleTimeout
}

// Fingerprint identifies a connection definition. The daemon uses it to
// notice that a definition changed and the connection must be re-opened.
func (c *Connection) Fingerprint() string {
	data, _ := json.Marshal(c)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// ResolvePassword returns the password, running PasswordCmd if configured.
func (c *Connection) ResolvePassword() (string, error) {
	if c.PasswordCmd == "" {
		return c.Password, nil
	}
	cmd := platform.Shell(c.PasswordCmd)
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("password_cmd failed: %w", err)
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// Duration is a time.Duration that (un)marshals as a string like "15m".
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"15m\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}
