// Package repl implements dbc's interactive mode.
package repl

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/reeflective/readline"
	"github.com/reeflective/readline/inputrc"
	"golang.org/x/term"

	"github.com/nojan1/dbc/internal/client"
	"github.com/nojan1/dbc/internal/config"
	"github.com/nojan1/dbc/internal/driver"
	"github.com/nojan1/dbc/internal/output"
	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// Options configure a REPL session.
type Options struct {
	Output   output.Options
	Pager    bool
	Timing   bool
	NoColor  bool
	History  string // history file; "" disables persistence
	Terminal bool   // force line editing on/off (default: detect)
}

// REPL is an interactive session on a named connection.
type REPL struct {
	cfg  *config.File
	cl   *client.Client
	opts Options

	name    string
	drv     driver.Driver
	dialect sqlcomplete.Dialect
	delim   string // statement delimiter, changed by DELIMITER (MySQL)
	lastSQL string // last statement run, for \save

	mu         sync.Mutex
	catalog    *protocol.Catalog
	catalogErr error
	catalogGen int // bumps on connection switch to drop stale loads

	tty  bool
	out  io.Writer
	errw io.Writer
	sigs chan os.Signal
}

// DefaultHistoryPath returns the history file location.
func DefaultHistoryPath() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "dbc", "history")
}

// Run starts the REPL on the named connection. It reads from the terminal
// with line editing and completion, or plain lines when stdin is not a
// terminal.
func Run(cfg *config.File, cl *client.Client, name string, opts Options) error {
	r := &REPL{
		cfg:  cfg,
		cl:   cl,
		opts: opts,
		tty:  term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())),
		out:  os.Stdout,
		errw: os.Stderr,
		sigs: make(chan os.Signal, 1),
	}
	if !r.tty {
		r.opts.Pager = false
		r.opts.NoColor = true
	}
	if err := r.connect(name); err != nil {
		return err
	}
	signal.Notify(r.sigs, os.Interrupt)
	defer signal.Stop(r.sigs)

	var rd reader
	if r.tty {
		rd = r.newLineEditor()
		end := ";"
		if r.dialect.BatchSeparator != "" {
			end = "; or " + r.dialect.BatchSeparator
		}
		fmt.Fprintf(r.out, "Connected to %s (%s). End statements with %s, \\? for help, \\q to quit.\n",
			r.name, r.drv.Name(), end)
	} else {
		rd = &lineReader{r: bufio.NewReader(os.Stdin), complete: r.isComplete}
	}

	failed := false
	for {
		text, err := rd.Readline()
		if errors.Is(err, readline.ErrInterrupt) {
			continue
		}
		eof := errors.Is(err, io.EOF)
		if err != nil && !eof {
			return err
		}
		text = strings.TrimSpace(text)
		if text != "" {
			quit, ok := r.handle(text)
			failed = failed || !ok
			if quit {
				break
			}
		}
		if eof {
			if r.tty {
				fmt.Fprintln(r.out)
			}
			break
		}
	}
	if failed && !r.tty {
		return exitStatus(1)
	}
	return nil
}

// exitStatus lets scripted (non-terminal) runs fail when a statement failed.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// ExitCode returns the process exit code for an error returned by Run, and
// whether it is an exit-status-only error.
func ExitCode(err error) (int, bool) {
	var e exitStatus
	if errors.As(err, &e) {
		return int(e), true
	}
	return 0, false
}

// connect switches the REPL to a connection, opening its session.
func (r *REPL) connect(name string) error {
	conn, err := r.cfg.Get(name)
	if err != nil {
		return err
	}
	drv, err := driver.Get(conn.Driver)
	if err != nil {
		return err
	}
	ctx, stop := r.interruptible()
	_, err = r.cl.QueryContext(ctx, r.cfg, name, "", client.QueryOptions{})
	stop()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	r.mu.Lock()
	r.name, r.drv, r.dialect, r.delim = name, drv, drv.Dialect(), ";"
	r.catalog, r.catalogErr = nil, nil
	r.catalogGen++
	r.mu.Unlock()
	if r.tty {
		go r.loadCatalog(false)
	}
	return nil
}

// interruptible returns a context cancelled by Ctrl-C (SIGINT).
func (r *REPL) interruptible() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	for len(r.sigs) > 0 { // drop stale signals
		<-r.sigs
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-r.sigs:
			cancel()
		case <-done:
		}
	}()
	return ctx, func() { close(done); cancel() }
}

func (r *REPL) loadCatalog(refresh bool) error {
	r.mu.Lock()
	gen, name := r.catalogGen, r.name
	r.mu.Unlock()
	cat, err := r.cl.Catalog(context.Background(), r.cfg, name, refresh)
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen != r.catalogGen {
		return nil // connection switched meanwhile
	}
	r.catalogErr = err
	if err == nil {
		r.catalog = cat
	}
	return err
}

// ensureCatalog loads the catalog synchronously if it is not loaded yet.
func (r *REPL) ensureCatalog() (*protocol.Catalog, error) {
	r.mu.Lock()
	cat := r.catalog
	r.mu.Unlock()
	if cat != nil {
		return cat, nil
	}
	if err := r.loadCatalog(false); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.catalog, nil
}

func (r *REPL) completer() *sqlcomplete.Completer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return sqlcomplete.New(r.dialect, r.catalog)
}

func (r *REPL) prompt() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.name
	if r.catalog != nil && r.catalog.Database != "" {
		p += ":" + r.catalog.Database
	}
	if r.opts.NoColor {
		return p + "> "
	}
	return "\x1b[1;32m" + p + "\x1b[0m> "
}

// isComplete decides whether Enter submits the buffer.
func (r *REPL) isComplete(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "exit", "quit", "help":
		return true
	}
	return r.dialect.IsComplete(text, r.delim)
}

// handle runs one submitted command. It returns quit=true to leave the REPL
// and ok=false if the command failed.
func (r *REPL) handle(text string) (quit, ok bool) {
	switch strings.ToLower(text) {
	case "exit", "quit":
		return true, true
	case "help":
		text = `\?`
	}
	if strings.HasPrefix(text, `\`) {
		return r.meta(text)
	}
	return false, r.execute(text)
}

// execute runs SQL and prints the result. It returns false on any error.
func (r *REPL) execute(sql string) bool {
	send := sql
	if r.dialect.DelimiterCommand {
		// The server side starts every request with ";", so carry over a
		// delimiter set earlier, and remember one set now.
		if r.delim != ";" {
			send = "DELIMITER " + r.delim + "\n" + sql
		}
		stmts, rest, final := r.dialect.Split(sql, r.delim)
		r.delim = final
		if len(stmts) == 0 && rest == "" {
			return true // only DELIMITER commands (or comments)
		}
	}
	r.lastSQL = sql
	return r.run(send)
}

// run sends SQL as-is and prints the result. It returns false on any error.
func (r *REPL) run(sql string) bool {
	ctx, stop := r.interruptible()
	start := time.Now()
	res, err := r.cl.QueryContext(ctx, r.cfg, r.name, sql, client.QueryOptions{})
	elapsed := time.Since(start)
	cancelled := ctx.Err() != nil
	stop()

	if cancelled {
		fmt.Fprintln(r.errw, "query cancelled")
		return false
	}
	if err != nil {
		r.printError(err.Error())
		return false
	}
	// On a terminal everything is collected (for the pager) in order;
	// otherwise results go to stdout and messages to stderr as they come.
	var buf bytes.Buffer
	out, msgs := io.Writer(&buf), io.Writer(&buf)
	if !r.tty {
		out, msgs = r.out, r.errw
	}
	hideCounts := r.opts.Output.Format != output.Table
	if err := output.WriteResult(out, msgs, res, r.opts.Output, hideCounts); err != nil {
		r.printError(err.Error())
		return false
	}
	if r.opts.Timing {
		fmt.Fprintf(msgs, "Time: %s\n", formatDuration(elapsed))
	}
	r.page(buf.Bytes())
	if sqlcompleteTouchesSchema(sql) {
		go r.loadCatalog(false) // the daemon dropped its cached copy
	}
	return !res.HasErrors()
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000)
	}
	return d.Round(time.Millisecond).String()
}

func (r *REPL) printError(msg string) {
	if r.opts.NoColor {
		fmt.Fprintln(r.errw, "error:", msg)
		return
	}
	fmt.Fprintf(r.errw, "\x1b[31merror:\x1b[0m %s\n", msg)
}

// --- input ---

type reader interface {
	Readline() (string, error)
}

// lineReader reads complete commands from a non-terminal input.
type lineReader struct {
	r        *bufio.Reader
	complete func(string) bool
}

func (l *lineReader) Readline() (string, error) {
	var b strings.Builder
	for {
		line, err := l.r.ReadString('\n')
		b.WriteString(line)
		if err != nil {
			return b.String(), err // io.EOF with whatever is left
		}
		if l.complete(b.String()) {
			return b.String(), nil
		}
	}
}

func (r *REPL) newLineEditor() *readline.Shell {
	rl := readline.NewShell(inputrc.WithApp("dbc"))
	_ = rl.Config.Set("completion-ignore-case", true)
	_ = rl.Config.Set("show-all-if-ambiguous", true)
	_ = rl.Config.Set("menu-complete-display-prefix", true)
	rl.Prompt.Primary(r.prompt)
	rl.Prompt.Secondary(func() string { return "-> " })
	rl.AcceptMultiline = func(line []rune) bool { return r.isComplete(string(line)) }
	rl.Completer = r.complete
	if !r.opts.NoColor {
		rl.SyntaxHighlighter = r.highlight
	}
	if r.opts.History != "" {
		if err := os.MkdirAll(filepath.Dir(r.opts.History), 0o700); err == nil {
			rl.History.AddFromFile("history", r.opts.History)
		}
	}
	return rl
}

// complete adapts the SQL completer (and meta commands) to readline.
func (r *REPL) complete(line []rune, cursor int) readline.Completions {
	if cursor > len(line) {
		cursor = len(line)
	}
	src := string(line)
	cur := len(string(line[:cursor]))

	var res sqlcomplete.Result
	if strings.HasPrefix(strings.TrimLeft(src, " \t"), `\`) {
		res = r.completeMeta(src[:cur])
	} else {
		res = r.completer().Complete(src, cur)
	}
	if len(res.Candidates) == 0 {
		return readline.Completions{}
	}
	sqlcomplete.SortCandidates(res.Candidates)

	// readline replaces the whitespace-delimited word before the cursor
	// (it cannot be told "replace nothing"), so we hand it that whole word
	// and prepend the part before our completion prefix (e.g. "c." in
	// "c.na") to every value.
	ws := strings.LastIndexAny(src[:cur], " \t\r\n") + 1
	if ws > cur-len(res.Prefix) {
		ws = cur - len(res.Prefix)
	}
	lead := src[ws : cur-len(res.Prefix)]
	vals := make([]readline.Completion, len(res.Candidates))
	for i, c := range res.Candidates {
		vals[i] = readline.Completion{Value: lead + c.Value, Display: c.Value, Description: c.Description, Tag: c.Tag}
	}
	// No NoSpace(...): readline applies it to every candidate and, when a
	// space is typed after an inserted one, cuts its last character even if
	// that is not one of the suffixes ("Users" + space -> "User ").
	// readline does not append a space after completions anyway.
	comps := readline.CompleteRaw(vals)
	comps.PREFIX = src[ws:cur]
	return comps
}

// highlight colours keywords, strings, numbers and comments.
func (r *REPL) highlight(line []rune) string {
	src := string(line)
	c := r.completer()
	funcs := map[string]bool{}
	for _, f := range r.dialect.Functions {
		funcs[strings.ToUpper(f)] = true
	}
	var b strings.Builder
	for _, t := range r.dialect.Lex.Tokenize(src) {
		color := ""
		switch t.Kind {
		case sqlcomplete.Word:
			if c.IsKeyword(t.Text) {
				color = "\x1b[1;34m"
			} else if funcs[strings.ToUpper(t.Text)] {
				color = "\x1b[36m"
			}
		case sqlcomplete.String:
			color = "\x1b[32m"
		case sqlcomplete.Number:
			color = "\x1b[35m"
		case sqlcomplete.Comment:
			color = "\x1b[90m"
		}
		if color == "" {
			b.WriteString(t.Text)
		} else {
			b.WriteString(color + t.Text + "\x1b[0m")
		}
	}
	return b.String()
}

// sqlcompleteTouchesSchema mirrors the daemon's check for statements that
// change the catalog (DDL, USE).
func sqlcompleteTouchesSchema(sql string) bool {
	for _, t := range sqlcomplete.Tokenize(sql) {
		switch t.Upper() {
		case "CREATE", "ALTER", "DROP", "USE", "RENAME", "SP_RENAME", "SEARCH_PATH":
			return true
		}
	}
	return false
}

// --- output paging ---

// page prints out, through a pager if it does not fit the terminal.
func (r *REPL) page(out []byte) {
	if len(out) == 0 {
		return
	}
	if r.opts.Pager {
		if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && !fits(out, w, h-1) {
			if err := runPager(out); err == nil {
				return
			}
		}
	}
	_, _ = r.out.Write(out)
}

func fits(out []byte, width, height int) bool {
	lines := 0
	for _, l := range bytes.Split(bytes.TrimRight(out, "\n"), []byte("\n")) {
		lines++
		if lines > height || utf8.RuneCount(l) > width {
			return false
		}
	}
	return true
}
