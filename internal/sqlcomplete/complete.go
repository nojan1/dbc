package sqlcomplete

import (
	"sort"
	"strings"

	"github.com/nojan1/dbc/internal/protocol"
)

// Dialect holds the engine specific bits the completer needs.
type Dialect struct {
	// Keywords are offered as completions and never taken for aliases.
	Keywords []string
	// Functions are offered (with a trailing "(") where expressions go.
	Functions []string
	// Quote quotes an identifier, e.g. [name] or "name".
	Quote func(string) string
	// BatchSeparator is a line-level separator such as "GO" (may be empty).
	BatchSeparator string
	// DefaultSchemas are searched for unqualified names (after the
	// catalog's default schema), e.g. "dbo" or "public".
	DefaultSchemas []string
	// SystemSchemas are only offered when typed explicitly ("sys.").
	SystemSchemas []string
	// Reserved words must be quoted when used as identifiers. When nil,
	// every keyword is treated as reserved.
	Reserved []string
	// LowerCaseIdents means unquoted identifiers fold to lower case (as in
	// PostgreSQL), so names containing upper case must be quoted.
	LowerCaseIdents bool
	// QualifyFunctions means user-defined functions must be called with
	// their schema (as in T-SQL).
	QualifyFunctions bool
	// Lex holds the lexical rules (quoting, comments, escapes).
	Lex Lex
	// DelimiterCommand means "DELIMITER x" lines change the statement
	// delimiter, as in the mysql client.
	DelimiterCommand bool
}

// Completion groups (tags)
const (
	TagColumns   = "columns"
	TagTables    = "tables"
	TagViews     = "views"
	TagFunctions = "functions"
	TagProcs     = "procedures"
	TagSchemas   = "schemas"
	TagAliases   = "tables in query"
	TagDatabases = "databases"
	TagKeywords  = "keywords"
)

// Candidate is one completion.
type Candidate struct {
	Value       string // inserted text
	Description string
	Tag         string
}

// Result holds completions for the word before the cursor.
type Result struct {
	// Prefix is the text immediately before the cursor that the chosen
	// candidate replaces.
	Prefix     string
	Candidates []Candidate
}

// Completer produces completions from a dialect and an optional catalog.
type Completer struct {
	Dialect  Dialect
	Catalog  *protocol.Catalog
	keywords map[string]bool
	reserved map[string]bool
}

// New creates a completer.
func New(d Dialect, cat *protocol.Catalog) *Completer {
	kw := make(map[string]bool, len(d.Keywords))
	for _, k := range d.Keywords {
		kw[strings.ToUpper(k)] = true
	}
	rs := kw
	if d.Reserved != nil {
		rs = make(map[string]bool, len(d.Reserved))
		for _, k := range d.Reserved {
			rs[strings.ToUpper(k)] = true
		}
	}
	return &Completer{Dialect: d, Catalog: cat, keywords: kw, reserved: rs}
}

// IsKeyword reports whether s is a dialect keyword.
func (c *Completer) IsKeyword(s string) bool { return c.keywords[strings.ToUpper(s)] }

// TableRef is a table referenced in a statement.
type TableRef struct {
	Schema, Name, Alias string
}

// context gathered around the cursor
type cursorCtx struct {
	partial   string   // text of the word being completed, up to the cursor
	qualifier []string // identifiers before the partial, separated by dots
	prev      *Token   // previous significant token before the qualified name
	clause    string   // nearest clause keyword before the cursor
	refs      []TableRef
}

// Complete returns completions for src with the cursor at byte offset cur.
func (c *Completer) Complete(src string, cur int) Result {
	if cur > len(src) {
		cur = len(src)
	}
	toks := c.Dialect.Lex.Tokenize(src)

	// Find the token touching the cursor.
	at := -1
	for i, t := range toks {
		if t.Start < cur && cur <= t.End {
			at = i
			break
		}
	}
	cx := cursorCtx{}
	if at >= 0 {
		t := toks[at]
		inside := cur < t.End || t.Unterminated || (t.Kind == Comment && strings.HasPrefix(t.Text, "--"))
		if (t.Kind == String || t.Kind == Comment) && inside {
			return Result{} // no completion inside strings or comments
		}
		if t.Kind == Word || t.Kind == Quoted {
			cx.partial = src[t.Start:cur]
		} else {
			at++ // the cursor is after a non-word token
		}
	} else {
		at = len(toks)
	}
	// at now indexes the partial word token (or the insertion point).
	k := at - 1
	for k >= 1 && toks[k].Is('.') && toks[k-1].IsIdent() {
		cx.qualifier = append([]string{toks[k-1].Ident()}, cx.qualifier...)
		k -= 2
	}
	if k >= 0 && toks[k].Is('.') {
		// A dot after something that is not an identifier, e.g. "x.)."
		return Result{}
	}
	for ; k >= 0; k-- {
		if toks[k].Kind != Space && toks[k].Kind != Comment {
			cx.prev = &toks[k]
			break
		}
	}
	stmt := c.statementTokens(toks, src, cur)
	cx.refs = c.tableRefs(stmt)
	cx.clause = clauseBefore(toks, k)

	res := Result{Prefix: cx.partial}
	res.Candidates = c.candidates(&cx)
	if cx.partial != "" && strings.ContainsAny(cx.partial[:1], "[\"`") {
		c.requote(res.Candidates)
	}
	res.Candidates = filter(res.Candidates, cx.partial)
	return res
}

// requote quotes identifier candidates because the user started typing a
// quoted identifier.
func (c *Completer) requote(cands []Candidate) {
	for i, cd := range cands {
		if cd.Tag == TagKeywords || cd.Tag == TagFunctions || strings.ContainsAny(cd.Value[:1], "[\"`") {
			continue
		}
		name, suffix := cd.Value, ""
		if n := len(name); n > 0 && (name[n-1] == '.' || name[n-1] == '(') {
			name, suffix = name[:n-1], name[n-1:]
		}
		cands[i].Value = c.Dialect.Quote(name) + suffix
	}
}

func (c *Completer) candidates(cx *cursorCtx) []Candidate {
	prev := ""
	prevKind := TokenKind(-1)
	if cx.prev != nil {
		prev = cx.prev.Upper()
		prevKind = cx.prev.Kind
	}

	if len(cx.qualifier) > 0 {
		return c.qualified(cx, prev)
	}

	switch prev {
	case "FROM", "JOIN", "APPLY":
		return c.relations(true)
	case "UPDATE", "INTO", "TABLE", "TRUNCATE":
		return c.relations(false)
	case "EXEC", "EXECUTE", "PROCEDURE", "PROC", "CALL":
		return append(c.objects("", TagProcs, protocol.KindProcedure), c.schemas()...)
	case "USE", "DATABASE":
		return c.databases()
	}

	if cx.prev == nil {
		return c.keywordCands(cx.partial)
	}
	if cx.prev.Is(',') && cx.clause == "FROM" {
		return c.relations(true)
	}
	if (cx.prev.Is('(') || cx.prev.Is(',')) && cx.clause == "INTO" {
		// INSERT INTO t (col, col
		return c.columns(cx.refs, true)
	}
	// After an identifier or a closing paren we expect an alias or a
	// keyword (FROM t |, SELECT a |, COUNT(*) |).
	if (prevKind == Word && !c.IsKeyword(prev)) || prevKind == Quoted || cx.prev.Is(')') {
		return c.keywordCands(cx.partial)
	}

	// Expression position: columns first, then aliases, functions, keywords.
	var out []Candidate
	out = append(out, c.columns(cx.refs, false)...)
	out = append(out, c.aliasCands(cx.refs)...)
	out = append(out, c.functionCands(cx.partial)...)
	out = append(out, c.keywordCands(cx.partial)...)
	return out
}

// qualified completes "x.", "x.y." etc.
func (c *Completer) qualified(cx *cursorCtx, prev string) []Candidate {
	q := cx.qualifier
	last := q[len(q)-1]
	// alias.  or  table.
	if len(q) == 1 {
		for _, r := range cx.refs {
			if strings.EqualFold(r.Alias, last) || (r.Alias == "" && strings.EqualFold(r.Name, last)) {
				return c.columns([]TableRef{r}, true)
			}
		}
	}
	// schema.  -> objects in that schema
	if len(q) == 1 && c.isSchema(last) {
		switch prev {
		case "EXEC", "EXECUTE", "CALL":
			return c.objects(last, TagProcs, protocol.KindProcedure)
		case "FROM", "JOIN", "APPLY":
			return c.relationsIn(last, true)
		case "UPDATE", "INTO", "TABLE", "TRUNCATE":
			return c.relationsIn(last, false)
		}
		return append(c.relationsIn(last, true), c.objects(last, TagFunctions, protocol.KindFunction)...)
	}
	// table.  or  schema.table.  (not aliased in the statement)
	ref := TableRef{Name: last}
	if len(q) >= 2 {
		ref.Schema = q[len(q)-2]
	}
	if c.lookup(ref) != nil {
		return c.columns([]TableRef{ref}, true)
	}
	return nil
}

func (c *Completer) isSchema(name string) bool {
	if c.Catalog == nil {
		return false
	}
	for _, s := range c.Catalog.Schemas {
		if strings.EqualFold(s, name) {
			return true
		}
	}
	for _, o := range c.Catalog.Objects {
		if strings.EqualFold(o.Schema, name) {
			return true
		}
	}
	return false
}

// searchSchemas lists schemas used for unqualified names, in order.
func (c *Completer) searchSchemas() []string {
	var s []string
	if c.Catalog != nil && len(c.Catalog.SearchPath) > 0 {
		return c.Catalog.SearchPath
	}
	if c.Catalog != nil && c.Catalog.DefaultSchema != "" {
		s = append(s, c.Catalog.DefaultSchema)
	}
	return append(s, c.Dialect.DefaultSchemas...)
}

func (c *Completer) inSearchPath(schema string) bool {
	if schema == "" {
		return true
	}
	for _, s := range c.searchSchemas() {
		if strings.EqualFold(s, schema) {
			return true
		}
	}
	return false
}

// lookup finds the catalog object for a reference.
func (c *Completer) lookup(r TableRef) *protocol.Object {
	if c.Catalog == nil {
		return nil
	}
	var fallback *protocol.Object
	matches := 0
	for i := range c.Catalog.Objects {
		o := &c.Catalog.Objects[i]
		if !strings.EqualFold(o.Name, r.Name) {
			continue
		}
		if r.Schema != "" {
			if strings.EqualFold(o.Schema, r.Schema) {
				return o
			}
			continue
		}
		if c.inSearchPath(o.Schema) {
			return o
		}
		fallback = o
		matches++
	}
	if matches == 1 {
		return fallback
	}
	return nil
}

// Lookup resolves a possibly schema-qualified name ("dbo.T", "T").
func (c *Completer) Lookup(name string) *protocol.Object {
	toks := c.Dialect.Lex.Tokenize(name)
	var parts []string
	for _, t := range toks {
		if t.IsIdent() {
			parts = append(parts, t.Ident())
		}
	}
	switch len(parts) {
	case 0:
		return nil
	case 1:
		return c.lookup(TableRef{Name: parts[0]})
	default:
		return c.lookup(TableRef{Schema: parts[len(parts)-2], Name: parts[len(parts)-1]})
	}
}

func (c *Completer) quote(name string, partial string) string {
	if strings.HasPrefix(partial, "[") || strings.HasPrefix(partial, `"`) || strings.HasPrefix(partial, "`") {
		return c.Dialect.Quote(name)
	}
	if needsQuoting(name) || c.reserved[strings.ToUpper(name)] ||
		(c.Dialect.LowerCaseIdents && strings.ToLower(name) != name) {
		return c.Dialect.Quote(name)
	}
	return name
}

func needsQuoting(s string) bool {
	if s == "" {
		return true
	}
	for i, r := range s {
		if i == 0 && !isWordStart(r) || !isWordChar(r) {
			return true
		}
	}
	return false
}

// relations lists tables and views (and table functions in FROM) in the
// search path, plus schema names.
func (c *Completer) relations(withFuncs bool) []Candidate {
	out := c.relationsIn("", withFuncs)
	return append(out, c.schemas()...)
}

func (c *Completer) relationsIn(schema string, withFuncs bool) []Candidate {
	out := c.objects(schema, TagTables, protocol.KindTable)
	out = append(out, c.objects(schema, TagViews, protocol.KindView)...)
	if withFuncs {
		out = append(out, c.objects(schema, TagFunctions, protocol.KindTableFunction)...)
	}
	return out
}

// objects lists objects of a kind; schema "" means the search path.
func (c *Completer) objects(schema, tag, kind string) []Candidate {
	if c.Catalog == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []Candidate
	for _, o := range c.Catalog.Objects {
		if o.Kind != kind {
			continue
		}
		if schema == "" && !c.inSearchPath(o.Schema) || schema != "" && !strings.EqualFold(o.Schema, schema) {
			continue
		}
		key := strings.ToLower(o.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		v := c.quote(o.Name, "")
		if kind == protocol.KindFunction || kind == protocol.KindTableFunction {
			v += "("
		}
		desc := o.Kind
		if o.Schema != "" {
			desc = o.Schema + " " + o.Kind
		}
		out = append(out, Candidate{Value: v, Description: desc, Tag: tag})
	}
	return out
}

func (c *Completer) schemas() []Candidate {
	if c.Catalog == nil {
		return nil
	}
	sys := map[string]bool{}
	for _, s := range c.Dialect.SystemSchemas {
		sys[strings.ToLower(s)] = true
	}
	var out []Candidate
	seen := map[string]bool{}
	add := func(s string) {
		if s == "" || seen[strings.ToLower(s)] {
			return
		}
		seen[strings.ToLower(s)] = true
		out = append(out, Candidate{Value: c.quote(s, "") + ".", Description: "schema", Tag: TagSchemas})
	}
	for _, s := range c.Catalog.Schemas {
		if !sys[strings.ToLower(s)] {
			add(s)
		}
	}
	for _, o := range c.Catalog.Objects {
		if !sys[strings.ToLower(o.Schema)] {
			add(o.Schema)
		}
	}
	return out
}

func (c *Completer) databases() []Candidate {
	if c.Catalog == nil {
		return nil
	}
	out := make([]Candidate, 0, len(c.Catalog.Databases))
	for _, d := range c.Catalog.Databases {
		out = append(out, Candidate{Value: c.quote(d, ""), Description: "database", Tag: TagDatabases})
	}
	return out
}

// columns lists the columns of the referenced tables. With qualified=false
// and several tables, descriptions name the table each column belongs to.
func (c *Completer) columns(refs []TableRef, qualified bool) []Candidate {
	var out []Candidate
	seen := map[string]int{}
	for _, r := range refs {
		o := c.lookup(r)
		if o == nil {
			continue
		}
		owner := r.Alias
		if owner == "" {
			owner = o.Name
		}
		for _, col := range o.Columns {
			key := strings.ToLower(col.Name)
			desc := col.Type
			if !qualified && len(refs) > 1 {
				desc = col.Type + "  " + owner
			}
			if i, dup := seen[key]; dup {
				// Same column in several tables: show it once.
				out[i].Description = col.Type + "  (several tables)"
				continue
			}
			seen[key] = len(out)
			out = append(out, Candidate{Value: c.quote(col.Name, ""), Description: desc, Tag: TagColumns})
		}
	}
	return out
}

func (c *Completer) aliasCands(refs []TableRef) []Candidate {
	var out []Candidate
	seen := map[string]bool{}
	for _, r := range refs {
		name := r.Alias
		desc := "alias of " + r.Name
		if name == "" {
			name = r.Name
			desc = "table"
		}
		if seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		out = append(out, Candidate{Value: c.quote(name, "") + ".", Description: desc, Tag: TagAliases})
	}
	return out
}

func matchCase(word, partial string) string {
	p := strings.TrimLeft(partial, `["`+"`")
	if p != "" && strings.ToLower(p) == p {
		return strings.ToLower(word)
	}
	return word
}

func (c *Completer) keywordCands(partial string) []Candidate {
	out := make([]Candidate, 0, len(c.Dialect.Keywords))
	for _, k := range c.Dialect.Keywords {
		out = append(out, Candidate{Value: matchCase(k, partial), Tag: TagKeywords})
	}
	return out
}

func (c *Completer) functionCands(partial string) []Candidate {
	var out []Candidate
	for _, f := range c.Dialect.Functions {
		out = append(out, Candidate{Value: matchCase(f, partial) + "(", Description: "function", Tag: TagFunctions})
	}
	if c.Catalog != nil {
		seen := map[string]bool{}
		for _, o := range c.Catalog.Objects {
			if o.Kind != protocol.KindFunction || !c.inSearchPath(o.Schema) {
				continue
			}
			v := c.quote(o.Name, "") + "("
			if c.Dialect.QualifyFunctions {
				// user-defined scalar functions need their schema in T-SQL
				if o.Schema == "" {
					continue
				}
				v = c.quote(o.Schema, "") + "." + v
			}
			if !seen[v] {
				seen[v] = true
				out = append(out, Candidate{Value: v, Description: "function", Tag: TagFunctions})
			}
		}
	}
	return out
}

// filter keeps candidates matching the partial word (case-insensitively,
// ignoring an opening quote).
func filter(cands []Candidate, partial string) []Candidate {
	p := strings.ToLower(strings.TrimLeft(partial, `["`+"`"))
	if p == "" {
		return cands
	}
	out := cands[:0]
	for _, cd := range cands {
		v := strings.ToLower(strings.TrimLeft(cd.Value, `["`+"`"))
		if strings.HasPrefix(v, p) {
			out = append(out, cd)
		}
	}
	return out
}

// statementTokens returns the significant tokens of the statement containing
// the cursor (statements end at ';' or a batch separator line).
func (c *Completer) statementTokens(toks []Token, src string, cur int) []Token {
	var stmt []Token
	for _, t := range toks {
		end := t.Is(';') || (t.Kind == Word && c.Dialect.BatchSeparator != "" &&
			strings.EqualFold(t.Text, c.Dialect.BatchSeparator) && aloneOnLine(src, t))
		if end {
			if t.Start >= cur {
				break
			}
			stmt = stmt[:0]
			continue
		}
		if t.Kind != Space && t.Kind != Comment {
			stmt = append(stmt, t)
		}
	}
	return stmt
}

func aloneOnLine(src string, t Token) bool {
	ls := strings.LastIndexByte(src[:t.Start], '\n') + 1
	le := strings.IndexByte(src[t.End:], '\n')
	if le < 0 {
		le = len(src)
	} else {
		le += t.End
	}
	return IsSeparatorLine(src[ls:le], t.Text)
}

// tableRefs finds tables named after FROM, JOIN, UPDATE, INTO, ... together
// with their aliases.
func (c *Completer) tableRefs(stmt []Token) []TableRef {
	var refs []TableRef
	for i := 0; i < len(stmt); i++ {
		kw := stmt[i].Upper()
		switch kw {
		case "FROM", "JOIN", "UPDATE", "INTO", "APPLY":
		default:
			continue
		}
		j := i + 1
		for {
			ref, next, ok := c.parseRef(stmt, j)
			if !ok {
				break
			}
			refs = append(refs, ref)
			j = next
			if kw == "FROM" && j < len(stmt) && stmt[j].Is(',') {
				j++
				continue
			}
			break
		}
	}
	return refs
}

// parseRef parses "[schema.]name [[AS] alias]" at stmt[i].
func (c *Completer) parseRef(stmt []Token, i int) (TableRef, int, bool) {
	var parts []string
	dangling := false
	for i < len(stmt) && stmt[i].IsIdent() {
		if stmt[i].Kind == Word && c.IsKeyword(stmt[i].Text) && len(parts) == 0 {
			return TableRef{}, i, false
		}
		parts = append(parts, stmt[i].Ident())
		dangling = false
		i++
		if i < len(stmt) && stmt[i].Is('.') {
			i++
			dangling = true
			continue
		}
		break
	}
	if len(parts) == 0 || dangling {
		// nothing, or "schema." still being typed
		return TableRef{}, i, false
	}
	ref := TableRef{Name: parts[len(parts)-1]}
	if len(parts) >= 2 {
		ref.Schema = parts[len(parts)-2]
	}
	// Skip a table function's argument list.
	if i < len(stmt) && stmt[i].Is('(') {
		depth := 0
		for ; i < len(stmt); i++ {
			if stmt[i].Is('(') {
				depth++
			} else if stmt[i].Is(')') {
				depth--
				if depth == 0 {
					i++
					break
				}
			}
		}
	}
	if i < len(stmt) && stmt[i].Upper() == "AS" {
		i++
	}
	if i < len(stmt) && stmt[i].IsIdent() && !(stmt[i].Kind == Word && c.IsKeyword(stmt[i].Text)) {
		ref.Alias = stmt[i].Ident()
		i++
	}
	return ref, i, true
}

var clauseKeywords = map[string]bool{
	"SELECT": true, "FROM": true, "WHERE": true, "GROUP": true, "ORDER": true,
	"HAVING": true, "SET": true, "INTO": true, "VALUES": true, "ON": true,
	"JOIN": true, "UPDATE": true, "OUTPUT": true,
}

// clauseBefore finds the nearest clause keyword at or before toks[k] that is
// not inside a closed parenthesis.
func clauseBefore(toks []Token, k int) string {
	depth := 0
	for ; k >= 0; k-- {
		t := toks[k]
		switch {
		case t.Is(')'):
			depth++
		case t.Is('('):
			if depth > 0 {
				depth--
			}
		case depth == 0 && clauseKeywords[t.Upper()]:
			return t.Upper()
		}
	}
	return ""
}

// SortCandidates orders candidates within each tag alphabetically, keeping
// the tag order of first appearance.
func SortCandidates(cands []Candidate) {
	order := map[string]int{}
	for _, c := range cands {
		if _, ok := order[c.Tag]; !ok {
			order[c.Tag] = len(order)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if order[cands[i].Tag] != order[cands[j].Tag] {
			return order[cands[i].Tag] < order[cands[j].Tag]
		}
		return sortKey(cands[i].Value) < sortKey(cands[j].Value)
	})
}

func sortKey(v string) string { return strings.ToLower(strings.TrimLeft(v, `["`+"`")) }
