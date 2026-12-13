package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withStdin replaces os.Stdin with a file holding content.
func withStdin(t *testing.T, content string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
}

func TestReadSQLFileDash(t *testing.T) {
	withStdin(t, "\uFEFFSELECT 1;\nGO\n")
	got, err := readSQL(nil, "-")
	if err != nil || got != "SELECT 1;\nGO\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestReadSQLFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.sql")
	os.WriteFile(p, []byte("\uFEFFSELECT 2"), 0o600)
	if got, err := readSQL(nil, p); err != nil || got != "SELECT 2" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestReadSQLEmpty(t *testing.T) {
	withStdin(t, " \n\t")
	if _, err := readSQL(nil, "-"); err == nil || !strings.Contains(err.Error(), "no SQL in stdin") {
		t.Errorf("-f - with blank input: %v", err)
	}
	if _, err := readSQL(nil, ""); err == nil {
		t.Errorf("implicit stdin with blank input: no error")
	}
	p := filepath.Join(t.TempDir(), "e.sql")
	os.WriteFile(p, []byte("\uFEFF"), 0o600)
	if _, err := readSQL(nil, p); err == nil || !strings.Contains(err.Error(), "no SQL in "+p) {
		t.Errorf("empty file: %v", err)
	}
}

func TestReadSQLArgsAndFile(t *testing.T) {
	if _, err := readSQL([]string{"SELECT 1"}, "-"); err == nil {
		t.Error("args with -f accepted")
	}
}
