package saved

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// Template is the starting text for a new saved query.
func Template(connection, sql string) string {
	if strings.TrimSpace(sql) == "" {
		sql = "SELECT 1;"
	}
	return "-- description: \n" +
		"-- connection: " + connection + "\n" +
		strings.TrimRight(sql, "\n") + "\n" +
		`
-- Settings are the "-- key: value" lines at the top:
--   -- description: TEXT       shown by 'dbc saved list'
--   -- connection: NAME        used when 'dbc run' is given no connection
--   -- driver: mssql|postgres|mysql   refuse to run on other databases
--   -- param: NAME TYPE[?] [= DEFAULT]   used in the SQL as :NAME
--        types: int number text date timestamp bool ident raw
--               list<int> list<number> list<text> list<date>  (for IN :name)
--        ? makes a parameter optional (NULL when not given)
-- (This help can be deleted.)
`
}

// ErrUnchanged is returned by Edit (with refuseUnchanged) when the text
// was not changed, e.g. a new query left as the template.
var ErrUnchanged = errors.New("not saved: nothing was changed")

// Edit opens text in the user's editor ($VISUAL, $EDITOR, vi) and saves the
// result as name once it is valid. On a terminal an invalid result can be
// edited again. lexFor picks the lexer used to check placeholders.
func Edit(name, text string, refuseUnchanged bool, lexFor func(*Query) sqlcomplete.Lex, in io.Reader, out io.Writer) (*Query, []string, error) {
	if err := ValidateName(name); err != nil {
		return nil, nil, err
	}
	f, err := os.CreateTemp("", "dbc-query-*.sql")
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(f.Name())
	f.Close()
	initial := text
	answers := bufio.NewReader(in)
	for {
		if err := os.WriteFile(f.Name(), []byte(text), 0o600); err != nil {
			return nil, nil, err
		}
		if err := runEditor(f.Name()); err != nil {
			return nil, nil, err
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			return nil, nil, err
		}
		text = string(b)
		if text == initial && refuseUnchanged {
			return nil, nil, ErrUnchanged
		}
		q, err := Parse(name, text)
		var warnings []string
		if err == nil {
			warnings, err = q.Check(lexFor(q))
		}
		if err == nil {
			q, err = Save(name, text)
			return q, warnings, err
		}
		fmt.Fprintf(out, "error: %v\nEdit again? [Y/n] ", err)
		line, rerr := answers.ReadString('\n')
		if rerr != nil && line == "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "n") {
			return nil, nil, errors.New("not saved")
		}
	}
}

func runEditor(path string) error {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	// Through sh, so EDITOR may carry arguments ("code --wait").
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("editor %q: %w", editor, err)
	}
	return nil
}

// Prompt asks for required parameters missing from args.
func Prompt(q *Query, args map[string]string, in io.Reader, out io.Writer) error {
	r := bufio.NewReader(in)
	for _, p := range q.Missing(args) {
		fmt.Fprintf(out, "%s (%s): ", p.Name, p.Type)
		line, err := r.ReadString('\n')
		if err != nil && line == "" {
			fmt.Fprintln(out)
			return fmt.Errorf("no value for %s", p.Name)
		}
		args[p.Name] = strings.TrimRight(line, "\r\n")
	}
	return nil
}

// SplitArgs splits "a=1 b='x y' conn" like a shell would (quotes, no
// expansion). Used for \run in interactive mode.
func SplitArgs(s string) ([]string, error) {
	var (
		out   []string
		cur   strings.Builder
		in    bool
		quote rune
	)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	if in {
		out = append(out, cur.String())
	}
	return out, nil
}

// SplitRunArgs separates NAME=VALUE parameters from at most one connection
// name.
func SplitRunArgs(args []string) (conn string, params map[string]string, err error) {
	params = map[string]string{}
	for _, a := range args {
		if k, v, ok := strings.Cut(a, "="); ok {
			if k == "" {
				return "", nil, fmt.Errorf("invalid parameter %q, expected NAME=VALUE", a)
			}
			params[k] = v
			continue
		}
		if conn != "" {
			return "", nil, fmt.Errorf("two connections given (%s and %s); parameters are NAME=VALUE", conn, a)
		}
		conn = a
	}
	return conn, params, nil
}
