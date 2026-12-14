package driver

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/nojan1/dbc/internal/config"
)

// ParseConnString splits a connection string into connection fields
// (including any password). The driver is taken from the string where
// possible (URL scheme or format); hint, if not empty, is used for strings
// that do not tell and must agree with those that do.
//
// Supported forms:
//
//	postgres://user:pw@host:5432/db?sslmode=require   (also postgresql://, jdbc:postgresql://)
//	host=localhost port=5432 dbname=db user=u          (libpq keyword/value)
//	mysql://user:pw@host:3306/db?tls=true              (also mariadb://, jdbc:mysql://)
//	user:pw@tcp(host:3306)/db?tls=true                 (go-sql-driver)
//	sqlserver://user:pw@host:1433/instance?database=db
//	Server=tcp:host,1433;Database=db;User Id=u;Password=pw   (ADO.NET)
//	jdbc:sqlserver://host:1433;databaseName=db;user=u;password=pw
func ParseConnString(s, hint string) (*config.Connection, error) {
	s = strings.TrimSpace(s)
	if hint != "" {
		d, err := Get(hint)
		if err != nil {
			return nil, err
		}
		hint = d.Name()
	}
	detected := detectDriver(s)
	if detected == "" {
		detected = hint
	}
	if detected == "" {
		return nil, fmt.Errorf("cannot tell the database type from the connection string; pass --driver")
	}
	if hint != "" && hint != detected {
		return nil, fmt.Errorf("connection string is for %s, not %s", detected, hint)
	}
	var (
		c   *config.Connection
		err error
	)
	switch detected {
	case "postgres":
		c, err = parsePostgresConnString(s)
	case "mysql":
		c, err = parseMySQLConnString(s)
	case "mssql":
		c, err = parseMSSQLConnString(s)
	default:
		return nil, fmt.Errorf("connection strings are not supported for %s", detected)
	}
	if err != nil {
		return nil, fmt.Errorf("%s connection string: %w", detected, err)
	}
	c.Driver = detected
	return c, nil
}

func detectDriver(s string) string {
	lower := strings.ToLower(strings.TrimPrefix(strings.ToLower(s), "jdbc:"))
	if scheme, _, ok := strings.Cut(lower, "://"); ok {
		switch scheme {
		case "postgres", "postgresql":
			return "postgres"
		case "mysql", "mariadb":
			return "mysql"
		case "sqlserver", "mssql":
			return "mssql"
		}
		return ""
	}
	if strings.Contains(lower, "@tcp(") || strings.Contains(lower, "@unix(") ||
		strings.HasPrefix(lower, "tcp(") || strings.HasPrefix(lower, "unix(") {
		return "mysql"
	}
	for _, kv := range strings.Split(lower, ";") {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.TrimSpace(k) {
		case "server", "data source", "address", "addr", "network address":
			return "mssql"
		}
	}
	for _, kv := range strings.Fields(lower) {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "host", "hostaddr", "dbname", "port", "user", "sslmode":
			return "postgres"
		}
	}
	return ""
}

// parseURL parses scheme://user:pw@host:port/path?query, refusing input
// that url.Parse would silently truncate.
func parseURL(s string) (*url.URL, error) {
	s = strings.TrimPrefix(s, "jdbc:")
	if i := strings.Index(s, "://"); i >= 0 {
		s = strings.ToLower(s[:i]) + s[i:]
	}
	if strings.Contains(s, "#") {
		// url.Parse would cut the rest off as a fragment
		return nil, fmt.Errorf("unexpected '#' (percent-encode it as %%23 in the password)")
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("%w (special characters in the password must be percent-encoded)", err)
	}
	return u, nil
}

func setHostPort(c *config.Connection, hostport string) error {
	host, port := hostport, ""
	if strings.HasPrefix(hostport, "[") { // [::1]:5432
		if end := strings.Index(hostport, "]"); end > 0 {
			host, port = hostport[1:end], strings.TrimPrefix(hostport[end+1:], ":")
		}
	} else if h, p, ok := strings.Cut(hostport, ":"); ok && !strings.Contains(p, ":") {
		host, port = h, p
	}
	c.Host = host
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return fmt.Errorf("invalid port %q", port)
		}
		c.Port = n
	}
	return nil
}

func setParam(c *config.Connection, k, v string) {
	if c.Params == nil {
		c.Params = map[string]string{}
	}
	c.Params[k] = v
}

// --- PostgreSQL ---

func parsePostgresConnString(s string) (*config.Connection, error) {
	c := &config.Connection{}
	var kv map[string]string
	if strings.Contains(s, "://") {
		u, err := parseURL(s)
		if err != nil {
			return nil, err
		}
		if strings.Contains(u.Host, ",") {
			return nil, fmt.Errorf("multiple hosts are not supported (use --dsn)")
		}
		if u.Host != "" {
			if err := setHostPort(c, u.Host); err != nil {
				return nil, err
			}
		}
		if u.User != nil {
			c.User = u.User.Username()
			c.Password, _ = u.User.Password()
		}
		c.Database = strings.TrimPrefix(u.Path, "/")
		kv = map[string]string{}
		for k, v := range u.Query() {
			kv[k] = v[len(v)-1]
		}
	} else {
		var err error
		if kv, err = parseLibpqKeywords(s); err != nil {
			return nil, err
		}
	}
	for k, v := range kv {
		switch k {
		case "host":
			if strings.Contains(v, ",") {
				return nil, fmt.Errorf("multiple hosts are not supported (use --dsn)")
			}
			c.Host = v
		case "port":
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("invalid port %q", v)
			}
			c.Port = n
		case "user":
			c.User = v
		case "password":
			c.Password = v
		case "dbname":
			c.Database = v
		default:
			setParam(c, k, v)
		}
	}
	return c, nil
}

// parseLibpqKeywords parses "key=value key='quoted value'" strings.
func parseLibpqKeywords(s string) (map[string]string, error) {
	out := map[string]string{}
	i := 0
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return out, nil
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq < 0 {
			return nil, fmt.Errorf("missing '=' after %q", s[i:])
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		for i < len(s) && s[i] == ' ' {
			i++
		}
		var val strings.Builder
		if i < len(s) && s[i] == '\'' {
			i++
			for {
				if i >= len(s) {
					return nil, fmt.Errorf("unterminated quoted value for %s", key)
				}
				if s[i] == '\\' && i+1 < len(s) {
					val.WriteByte(s[i+1])
					i += 2
					continue
				}
				if s[i] == '\'' {
					i++
					break
				}
				val.WriteByte(s[i])
				i++
			}
		} else {
			for i < len(s) && s[i] != ' ' && s[i] != '\t' {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				val.WriteByte(s[i])
				i++
			}
		}
		out[key] = val.String()
	}
}

// --- MySQL ---

func parseMySQLConnString(s string) (*config.Connection, error) {
	c := &config.Connection{}
	var query string
	if strings.Contains(s, "://") {
		u, err := parseURL(s)
		if err != nil {
			return nil, err
		}
		if u.Host != "" {
			if err := setHostPort(c, u.Host); err != nil {
				return nil, err
			}
		}
		if u.User != nil {
			c.User = u.User.Username()
			c.Password, _ = u.User.Password()
		}
		c.Database = strings.TrimPrefix(u.Path, "/")
		query = u.RawQuery
	} else {
		// [user[:password]@][net[(addr)]]/dbname[?params], split the way
		// go-sql-driver does: the last '/' starts the database name.
		slash := strings.LastIndex(s, "/")
		if slash < 0 {
			return nil, fmt.Errorf("missing '/' before the database name")
		}
		pre, post := s[:slash], s[slash+1:]
		netaddr := pre
		if at := strings.LastIndex(pre, "@"); at >= 0 {
			user, pass, _ := strings.Cut(pre[:at], ":")
			c.User, c.Password = user, pass
			netaddr = pre[at+1:]
		}
		if netaddr != "" {
			proto, addr, ok := strings.Cut(netaddr, "(")
			if !ok || !strings.HasSuffix(addr, ")") {
				addr = ""
			} else {
				addr = strings.TrimSuffix(addr, ")")
			}
			switch proto {
			case "unix":
				c.Host = addr
			case "tcp", "tcp6":
				if addr != "" {
					if err := setHostPort(c, addr); err != nil {
						return nil, err
					}
				}
			default:
				return nil, fmt.Errorf("unsupported network %q", proto)
			}
		}
		db, q, _ := strings.Cut(post, "?")
		var err error
		if c.Database, err = url.PathUnescape(db); err != nil {
			return nil, err
		}
		query = q
	}
	if query != "" {
		vals, err := url.ParseQuery(query)
		if err != nil {
			return nil, err
		}
		for k, v := range vals {
			switch k {
			case "user":
				c.User = v[len(v)-1]
			case "password":
				c.Password = v[len(v)-1]
			default:
				setParam(c, k, v[len(v)-1])
			}
		}
	}
	return c, nil
}

// --- SQL Server ---

func parseMSSQLConnString(s string) (*config.Connection, error) {
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "jdbc:sqlserver://"):
		// jdbc:sqlserver://host[\instance][:port];key=value;...
		rest := s[len("jdbc:sqlserver://"):]
		server, props, _ := strings.Cut(rest, ";")
		if h, p, ok := strings.Cut(server, ":"); ok {
			server = h + "," + p
		}
		return parseADO("server=" + server + ";" + props)
	case strings.Contains(lower, "://"):
		return parseMSSQLURL(s)
	default:
		return parseADO(s)
	}
}

func parseMSSQLURL(s string) (*config.Connection, error) {
	u, err := parseURL(s)
	if err != nil {
		return nil, err
	}
	c := &config.Connection{}
	if err := setHostPort(c, u.Host); err != nil {
		return nil, err
	}
	if inst := strings.Trim(u.Path, "/"); inst != "" {
		c.Host += `\` + inst
	}
	if u.User != nil {
		c.User = u.User.Username()
		c.Password, _ = u.User.Password()
	}
	for k, v := range u.Query() {
		if err := setADOKey(c, k, v[len(v)-1]); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// parseADO parses "Server=host,1433;Database=db;User Id=u;Password=pw".
// Values may be quoted with "..." or '...' (doubled quotes escape) or {...}.
func parseADO(s string) (*config.Connection, error) {
	c := &config.Connection{}
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ';' || s[i] == ' ') {
			i++
		}
		if i >= len(s) {
			break
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq < 0 {
			return nil, fmt.Errorf("missing '=' after %q", s[i:])
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		for i < len(s) && s[i] == ' ' {
			i++
		}
		var val string
		if i < len(s) && (s[i] == '"' || s[i] == '\'' || s[i] == '{') {
			closer := s[i]
			if closer == '{' {
				closer = '}'
			}
			var b strings.Builder
			i++
			for {
				if i >= len(s) {
					return nil, fmt.Errorf("unterminated quoted value for %s", key)
				}
				if s[i] == closer {
					if i+1 < len(s) && s[i+1] == closer {
						b.WriteByte(closer)
						i += 2
						continue
					}
					i++
					break
				}
				b.WriteByte(s[i])
				i++
			}
			val = b.String()
		} else {
			end := strings.IndexByte(s[i:], ';')
			if end < 0 {
				end = len(s) - i
			}
			val = strings.TrimSpace(s[i : i+end])
			i += end
		}
		if err := setADOKey(c, key, val); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func setADOKey(c *config.Connection, key, val string) error {
	switch strings.ToLower(key) {
	case "server", "data source", "address", "addr", "network address":
		host := val
		for _, p := range []string{"tcp:", "np:", "lpc:"} {
			if strings.HasPrefix(strings.ToLower(host), p) {
				host = host[len(p):]
			}
		}
		if h, p, ok := strings.Cut(host, ","); ok {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				return fmt.Errorf("invalid port %q", p)
			}
			host, c.Port = strings.TrimSpace(h), n
		}
		if hostOnly, inst, ok := strings.Cut(host, `\`); ok && (hostOnly == "." || strings.EqualFold(hostOnly, "(local)")) {
			host = `localhost\` + inst
		} else if host == "." || strings.EqualFold(host, "(local)") {
			host = "localhost"
		}
		c.Host = host
	case "port":
		n, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("invalid port %q", val)
		}
		c.Port = n
	case "database", "initial catalog", "databasename":
		c.Database = val
	case "user id", "uid", "user", "username":
		c.User = val
	case "password", "pwd":
		c.Password = val
	case "instancename":
		c.Host += `\` + val
	default:
		setParam(c, key, val)
	}
	return nil
}
