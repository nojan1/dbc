# dbc

A command line tool for querying databases through **named connections**
that stay open between calls.

The first query on a connection spawns a small background daemon that holds
the database session. Later calls reuse it, so you skip the TCP/TLS/login cost
on every invocation, and session state (temp tables, `SET` options, `USE`,
even an open transaction) carries over from one call to the next. Idle
sessions are closed after a timeout, and the daemon exits by itself once
nothing is left open. One daemon per user serves all connections.

Supported databases: **Microsoft SQL Server**, **PostgreSQL** and
**MySQL/MariaDB** (see [Adding a driver](#adding-a-driver) for more).

## Install

Download a build from the
[releases page](https://github.com/nojan1/dbc/releases/latest).

**Debian and Ubuntu** (amd64 or arm64; includes bash, zsh and fish
completions): download `dbc_<version>_<arch>.deb` and install it with

```sh
sudo apt install ./dbc_<version>_<arch>.deb
```

**Fedora, RHEL, openSUSE and other RPM-based distributions** (x86_64 or
aarch64; includes bash, zsh and fish completions): download
`dbc-<version>-1.<arch>.rpm` and install it with

```sh
sudo dnf install ./dbc-<version>-1.<arch>.rpm
```

**Windows** (amd64 or arm64): download `dbc_<version>_windows_<arch>.zip`,
extract `dbc.exe` and put it in a folder on your `PATH`. See
[Windows](#windows) below for what differs there.

Each release also has a `SHA256SUMS` file for checking the downloads
(`sha256sum -c SHA256SUMS --ignore-missing`).

**Nix / NixOS:** `nix run github:nojan1/dbc`, or see
[Nix / NixOS](#nix--nixos) for the flake and the NixOS module.

**From source** (Go 1.26 or later):

```sh
go install github.com/nojan1/dbc@latest
```

### Windows

dbc runs on Windows 10 (version 1803) and later, which have the Unix-domain
sockets the daemon uses. On Windows:

- the config is in `%AppData%\dbc\config.json`;
- the daemon's files are in `%TEMP%\dbc\`;
- `password_cmd` runs through `cmd /C`;
- the editor for saved queries defaults to `notepad` (`$VISUAL` and
  `$EDITOR` are honoured);
- the interactive pager is off unless `$DBC_PAGER` or `$PAGER` is set.

## Quick start

```sh
# 1. Define a connection once
dbc conn add prod --host db.example.com --user app --database Sales --ask-password

# 2. Query it (the daemon starts automatically)
dbc query prod "SELECT TOP 5 name, create_date FROM sys.tables"
dbc q prod -o json "SELECT * FROM dbo.Customers WHERE Id = 42" | jq .
dbc q prod -f script.sql             # GO batch separators are supported
gunzip -c dump.sql.gz | dbc q prod -f -   # "-f -" reads the script from stdin
echo "SELECT @@VERSION" | dbc q prod -o plain --no-header

# PostgreSQL works the same way
dbc conn add app --driver postgres --host localhost --user app --database app --password-cmd 'pass show db/app'
dbc q app "SELECT * FROM users LIMIT 5"

# ... and so does MySQL / MariaDB
dbc conn add shop --driver mysql --host db --user shop --database shop --ask-password

# 3. See what's open
dbc status
```

## Tables and columns

```sh
dbc tables prod                     # tables and views (aliases: ls, dt)
dbc tables prod 'sales.*'           # glob on name or schema.name; plain text = substring
dbc tables prod -r usp_             # procedures and functions instead
dbc tables prod --system sys.       # include sys / INFORMATION_SCHEMA
dbc describe prod dbo.Customers     # columns, types, nullability (aliases: desc, d)
dbc desc prod orders -o json
```

These read the metadata the daemon caches per connection (the same data used
for completion). `--refresh` reloads it from the database.

## Shell completion

The completion scripts complete commands, flags and connection names. They
also complete **SQL inside `dbc query`** (keywords, tables, columns, aliases,
`alias.`/`schema.` prefixes) and table names for `dbc describe`/`dbc tables`,
using the daemon's cached metadata:

```sh
dbc q prod "SELECT * FROM Cu<Tab>                 # quoted SQL, one argument
dbc q prod "SELECT * FROM Customers c WHERE c.<Tab>   # columns via the alias
dbc q prod select name from Cu<Tab>               # or unquoted words
dbc desc prod Or<Tab>
```

| Shell | Notes |
| --- | --- |
| zsh | Works inside the open quote and keeps it open. The menu shows just the completed name and its type. Matching is case-sensitive unless you configure `matcher-list`. |
| fish | Works natively and matches case-insensitively. A unique match closes the quote; just keep typing, since the arguments are joined back into one statement. |
| bash | Needs the bash-completion package (on by default on NixOS). A unique match closes the quote, and you can keep typing as with fish. Matching is case-sensitive. For multiple matches inside a quote bash lists whole statements; add `set completion-prefix-display-length 3` to `~/.inputrc` to abbreviate the shared part. |

Limitations: only the text *before* the cursor is visible to shell completion
(`SELECT c.<Tab> FROM Customers c` cannot see the alias yet; type the `FROM`
first or use `dbc i`). For connections using `--password-cmd`, tables and
columns are only completed while the session is open in the daemon, because
completion never runs the password command. Keywords always complete.

Installing: the Nix package installs completions for all three shells. Otherwise:
`source <(dbc completion bash)`, `dbc completion zsh > "${fpath[1]}/_dbc"`,
`dbc completion fish > ~/.config/fish/completions/dbc.fish`.

## Interactive mode

```sh
dbc i prod                    # or: dbc interactive prod, or dbc q prod (no SQL)
```

```
prod:Sales> SELECT c.Name, o.Total
         -> FROM dbo.Customers c JOIN dbo.Orders o ON o.CustomerId = c.CustomerId
         -> WHERE o.Total > 100;
```

- Statements can span several lines. Enter runs the statement once it ends
  with `;` (SQL Server also accepts a line containing only `GO` or `GO n`).
  PostgreSQL `$$ … $$` bodies may contain `;`; in MySQL use `DELIMITER //`
  as in the mysql client.
- **Tab completion** is context aware and uses metadata (schemas, tables,
  views, columns with types, procedures, functions, databases) that the
  daemon caches per connection:
  - after `FROM`/`JOIN`/`UPDATE`/`INTO`: tables, views and schemas;
    `sales.` lists that schema's objects;
  - in `SELECT`/`WHERE`/`ON`/`SET`/`ORDER BY`/...: columns of the tables
    used in the statement (even if the `FROM` comes after the cursor), plus
    aliases, functions and keywords;
  - `alias.` and `table.` complete that table's columns;
  - `INSERT INTO t (` completes t's columns, `EXEC` completes procedures,
    and `USE` completes databases;
  - keywords follow the case you type (`sel` gives `select`); names that
    need it are bracketed (`[Order Details]`).
- Syntax highlighting, persistent history (`~/.local/state/dbc/history`,
  Ctrl-R to search), and emacs or vi keys (honours `~/.inputrc`, `$if dbc`).
- Output that does not fit the terminal goes through `$DBC_PAGER`, `$PAGER`
  or `less -SRFX` (`\pager` toggles this, and `--no-pager` turns it off).
- Ctrl-C cancels the running query, and Ctrl-D or `\q` quits.
- The session lives in the daemon. It is the same session `dbc query` uses,
  so temp tables or an open transaction stay available after you leave.
- Metadata is cached by the daemon and reloaded automatically after DDL or
  `USE`. Run `\refresh` after schema changes made elsewhere.

Meta commands:

| Command | |
| --- | --- |
| `\?` / `help` | help |
| `\q` / `quit` / `exit` | quit |
| `\c NAME` | switch to another connection |
| `\l` | list connections |
| `\dt [PATTERN]` | list tables and views (`*`/`?` wildcards or substring) |
| `\df [PATTERN]` | list procedures and functions |
| `\d NAME` | describe a table or view |
| `\o [table\|plain\|csv\|json]` | show or set the output format |
| `\timing` | toggle timing |
| `\pager` | toggle the pager |
| `\refresh` | reload completion metadata |
| `\i FILE` | run a SQL file |

When stdin is not a terminal (`dbc i prod < script.sql`), statements are
read and run one at a time without line editing. The exit status is 1 if
any statement failed.

## Connections

```sh
dbc conn add NAME [flags]     # --host --port --user --database --param k=v ...
dbc conn add NAME 'CONNECTION-STRING' [flags]
dbc conn list                 # also shows which ones are open in the daemon
dbc conn show NAME            # password masked
dbc conn test NAME            # connect (or verify the open session)
dbc conn rm NAME...           # also closes the open session
```

A connection string can be given instead of (or together with) the flags.
The database type is detected from it, it is split into the usual fields,
and flags given explicitly override its parts:

```sh
dbc conn add app  'postgres://app@db.example.com/app?sslmode=require' --password-cmd 'pass show db/app'
dbc conn add app2 'host=/run/postgresql dbname=app'                     # libpq keyword/value
dbc conn add shop 'mysql://shop@db:3306/shop'  --ask-password            # also mariadb://
dbc conn add shop2 'shop@tcp(db:3306)/shop?tls=true' --database shop_test
dbc conn add crm  'Server=tcp:sql1,1433;Database=Crm;User Id=app;Encrypt=True' --ask-password
dbc conn add crm2 'sqlserver://app@sql1/SQLEXPRESS?database=Crm'
# jdbc:postgresql://, jdbc:mysql:// and jdbc:sqlserver:// strings work too
```

A password inside the string is stored in plain text like `--password`;
leave it out to use `--password-cmd` or `--ask-password`.

Ways to supply the password:

| Flag | Stored | Notes |
| --- | --- | --- |
| `--ask-password` | in config (plain text, mode 0600) | prompts once at `add` time |
| `--password X` | in config (plain text, mode 0600) | ends up in shell history |
| `--password-cmd 'pass show db/prod'` | only the command | run by the CLI, on your terminal, **only when a session has to be opened**, not on every query |
| `--dsn 'sqlserver://…'` | the full DSN | passed to the driver verbatim; overrides all other fields |

SQL Server specifics: `--host 'server\INSTANCE'` selects a named instance, and
any [go-mssqldb parameter](https://github.com/microsoft/go-mssqldb#connection-parameters-and-dsn)
can be passed with `--param`, e.g. `--param encrypt=disable` or
`--param TrustServerCertificate=true`.

PostgreSQL specifics (`--driver postgres`, or `pg`/`postgresql`):

- A `--host` starting with `/` is a unix socket directory, e.g.
  `--host /run/postgresql` (peer authentication, no password needed).
  Without `--host`, the usual `PGHOST`/socket defaults apply.
- Any [libpq connection parameter](https://www.postgresql.org/docs/current/libpq-connect.html#LIBPQ-PARAMKEYWORDS)
  can be passed with `--param`, e.g. `--param sslmode=require`. `~/.pgpass`
  and the `PG*` environment variables of the daemon are honoured as well.
- Several statements can be sent at once; each one's rows and command tag
  (`INSERT 0 3`, `CREATE TABLE`, …) are shown, as are `RAISE NOTICE`
  messages. Errors are shown psql-style with `LINE n:` and a caret.
- Ctrl-C sends a cancel request to the server: the session, and an open
  transaction (now aborted, as in psql), survive.
- Completion follows the session's `search_path`; `SET search_path` refreshes
  it. Mixed-case names are offered quoted (`"Users"`); type `"U` to complete
  them.

MySQL / MariaDB specifics (`--driver mysql`, or `mariadb`):

- A `--host` starting with `/` is the path of a unix socket, e.g.
  `--host /run/mysqld/mysqld.sock`. The default is `localhost:3306` over TCP.
- `--param` takes [go-sql-driver options](https://github.com/go-sql-driver/mysql#parameters)
  (`--param tls=true`) and session variables (`--param "sql_mode='ANSI'"`).
- Scripts are split into statements like the mysql client does, including
  `DELIMITER` for procedure and trigger bodies; each statement reports its
  rows or `Query OK, N rows affected`. The first error stops the script.
- Ctrl-C runs `KILL QUERY` for the statement: the session and any open
  transaction survive.
- Completion covers the current database (`USE` refreshes it); other
  databases are offered as `db.` prefixes.

## Saved queries

Saved queries are `.sql` files in `~/.config/dbc/queries/` (next to the
config file, or `$DBC_QUERIES_DIR`). Settings are `-- key: value` comment
lines at the top; parameters are used as `:name`:

```sql
-- description: Orders for a customer since a date
-- connection: prod
-- param: customer text
-- param: since date = 2026-01-01
-- param: statuses list<text> = open,closed
-- param: min number?
SELECT Id, Status, Total FROM Orders
WHERE Customer = :customer AND Created >= :since AND Status IN :statuses
  AND (:min IS NULL OR Total >= :min)
```

```sh
dbc saved edit orders/by-customer        # create or change it in $VISUAL / $EDITOR
dbc saved add active -d "Active sessions" --connection prod "SELECT ..."   # or -f FILE / stdin
dbc saved list [PATTERN]                 # name, description, parameters, connection
dbc saved show NAME | rm NAME

dbc run orders/by-customer customer=42                   # default connection
dbc run orders/by-customer staging "customer=O'Brien" -o json
dbc run orders/by-customer customer=42 --dry-run         # print the SQL instead
```

- Arguments with `=` are parameters; another argument picks the connection.
  Missing required parameters are asked for on a terminal. Tab completes
  query names, parameter names (with types) and connections.
- Values are checked against their type and inserted as literals of the
  connection's dialect: `int`, `number`, `bool`, `date`, `timestamp`,
  `text` (quoted and escaped, `N'..'` on SQL Server), `ident` (a quoted
  name, `schema.table` allowed), `list<int|number|text|date>` for
  `IN :name`, and `raw` (inserted unchecked: use with care). `?` makes a
  parameter optional (NULL when not given); `= value` gives a default.
- `:name` inside strings, comments, quoted names and PostgreSQL `$$` bodies
  is left alone, as is `::type`. A `:name` without a `-- param:` line is an
  error, so typos are caught when saving.
- `-- driver: postgres` restricts a query to one database type.
- The same file can run on all three databases if its SQL allows.
- Caveats: an optional list cannot be tested with `IS NULL` (give it a
  default instead). On MySQL, text is escaped for the default `sql_mode`;
  with `NO_BACKSLASH_ESCAPES` backslashes in values arrive doubled (quotes
  are still safe).

In interactive mode: `\saved [PATTERN]`, `\run NAME [p=v ...]` (on the
current connection), `\save NAME` (the last statement, opened in the
editor) and `\edit NAME`.

## Output

`-o table` (default), `-o plain`, `-o csv`, `-o json` or
`-o "formatstring:TEMPLATE"`. The default can be changed with
`dbc config set output json` or `$DBC_OUTPUT`.

- **table**: aligned, numbers right-aligned, `NULL` shown as `NULL`.
  `-w N` truncates wide cells.
- **plain**: tab-separated with a header row (`--no-header` drops it). Tabs,
  newlines and backslashes inside values are escaped (`\t`, `\n`, `\\`), so
  every row is one line.
- **csv**: RFC 4180 with a header row (`--no-header` drops it) and LF line
  endings; fields are quoted only when needed. As in PostgreSQL's
  `COPY ... CSV`, NULL is an empty field and an empty string is `""`.
  Several result sets are separated by a blank line.
- **json**: an array of objects per result set, keys in column order.
  Numbers (including `DECIMAL`/`MONEY`) stay exact JSON numbers. Several
  result sets give several consecutive JSON documents, which `jq` reads
  natively.
- **formatstring:TEMPLATE**: prints each row through a template, one line per
  row, with no header:

  ```sh
  dbc q prod -o "formatstring:{Name} <{Email}>" "SELECT * FROM dbo.Customers"
  dbc q prod -o "formatstring:Column 1 has value {1}" "SELECT ..."
  ```

  `{N}` is the Nth column (from 1) and `{name}` a column by name (exact case
  first, then case-insensitive). `{{` and `}}` are literal braces, and `\t`,
  `\n` and `\\` give a tab, a newline and a backslash. Values are written as
  they are, and NULL becomes an empty string. Unknown columns are an error.
  Placeholders use braces rather than `$1` so the template survives double
  quotes in the shell.

Result sets go to stdout. Messages (PRINT output, `(n rows affected)` in table
mode, and errors) go to stderr, in the order the server produced them. The
exit status is 1 if the server reported any error.

## Sessions and the daemon

```sh
dbc status                    # open sessions, idle time, time until close
dbc disconnect NAME | --all   # close sessions now
dbc daemon stop               # close everything and stop the daemon
dbc daemon log                # path of the daemon log
dbc q NAME --no-daemon "..."  # one-off direct connection (or DBC_NO_DAEMON=1)
```

Idle timeouts:

- Each session closes after being idle for its timeout: the per-connection
  `--idle-timeout`, otherwise the global setting (default `15m`, changed with
  `dbc config set idle_timeout 30m`).
- The daemon exits once it has no sessions and has had no requests for the
  global idle timeout.

Things to know:

- Each named connection has **exactly one** database session, so calls on the
  same connection run one at a time. Different connections run in parallel.
- Because the session persists, an uncommitted `BEGIN TRAN` stays open until
  you commit it, the session times out (the server rolls it back), or you run
  `dbc disconnect`.
- Ctrl-C on the CLI cancels the running query in the daemon. `--timeout 30s`
  sets a deadline.
- If the server drops the connection, the next call reconnects
  transparently. It only retries when the driver reports that nothing was
  sent, so statements are never run twice.
- Editing a connection (`conn add --force`) changes its fingerprint, and the
  daemon then re-opens the session with the new settings.
- If the binary is upgraded with a new wire protocol, the CLI replaces the old
  daemon automatically.

## Files

| What | Where |
| --- | --- |
| Config (connections, settings) | `$XDG_CONFIG_HOME/dbc/config.json` (override with `$DBC_CONFIG`) |
| Socket, lock, log | `$XDG_RUNTIME_DIR/dbc/` (falls back to `/tmp/dbc-$UID/`; override with `$DBC_RUNTIME_DIR`) |

The runtime directory is created with mode 0700 and the socket with 0600, so
only your user can reach the open sessions.

## Nix / NixOS

```sh
nix run github:nojan1/dbc -- --help
nix profile install github:nojan1/dbc
```

As a flake input, with the NixOS module:

```nix
{
  inputs.dbc.url = "github:nojan1/dbc";

  outputs = { nixpkgs, dbc, ... }: {
    nixosConfigurations.myhost = nixpkgs.lib.nixosSystem {
      modules = [
        dbc.nixosModules.default
        {
          programs.dbc = {
            enable = true;
            # Shell completion (commands, connection names, SQL tables and
            # columns). All default to true:
            # enableBashIntegration = true;
            # enableZshIntegration = true;
            # enableFishIntegration = true;
            # package = dbc.packages.x86_64-linux.default;
          };
        }
      ];
    };
  };
}
```

| Option | Default | Effect |
| --- | --- | --- |
| `programs.dbc.enable` | `false` | installs `dbc` |
| `programs.dbc.package` | this flake's package | the package to use |
| `programs.dbc.enableBashIntegration` | `true` | registers bash completion (bash-completion loads it lazily on first Tab; needs `programs.bash.completion.enable`, the NixOS default) |
| `programs.dbc.enableZshIntegration` | `true` | adds `_dbc` to zsh's `fpath` (needs `programs.zsh.enable` and `enableCompletion`) |
| `programs.dbc.enableFishIntegration` | `true` | adds the fish completion to `vendor_completions.d` (needs `programs.fish.enable`) |

Completion files are installed only for the enabled integrations (the binary
itself is installed without them), so `enableBashIntegration = false` really
turns bash completion off. The module warns when an integration cannot take
effect because the shell's own completion support is disabled.

Without the module, use the overlay (`nixpkgs.overlays = [ dbc.overlays.default ]`
and `environment.systemPackages = [ pkgs.dbc ]`), which installs all completion
files. For home-manager: `home.packages = [ dbc.packages.${system}.default ];`.

`nix flake check` evaluates the module in several NixOS configurations
(`nix/module-test.nix`).

When Go dependencies change, update `vendorHash` in `nix/package.nix`: set it
to `lib.fakeHash`, run `nix build`, and copy the hash it reports.

## Development

```sh
nix develop          # go, gopls
go test ./...
go build .

# PostgreSQL integration tests run when a server is given (nix flake check
# runs them against a throwaway server):
DBC_TEST_POSTGRES_DSN='postgres://postgres@localhost/postgres' go test ./internal/driver
# ... and the MySQL ones (go-sql-driver DSN; MySQL 8.4 and MariaDB 11.4 tested):
DBC_TEST_MYSQL_DSN='root:secret@tcp(127.0.0.1:3306)/test' go test ./internal/driver
# ... and the SQL Server ones (not part of nix flake check; e.g. in a container):
podman run -d --rm --name dbc-mssql -e ACCEPT_EULA=Y -e 'MSSQL_SA_PASSWORD=Dbc_Test_Pw1!' \
  -p 127.0.0.1:14330:1433 mcr.microsoft.com/mssql/server:2022-latest
DBC_TEST_MSSQL_DSN='sqlserver://sa:Dbc_Test_Pw1%21@127.0.0.1:14330?TrustServerCertificate=true' \
  go test ./internal/driver

# A fake in-memory database ("--driver fake") for trying out the CLI and the
# interactive mode without a server:
go build -tags fakedb -o /tmp/dbc-fake .
/tmp/dbc-fake conn add demo --driver fake --host x && /tmp/dbc-fake i demo
```

Layout:

```
main.go
internal/cli        cobra commands (completion.go: shell scripts + SQL hook)
internal/catalog    table listing / describe shared by CLI and REPL
internal/client     talks to the daemon, spawns it on demand
internal/daemon     session manager + unix socket server
internal/protocol   request/response types, runtime paths
internal/driver     database adapters (driver.go: interface, mssql.go, postgres.go, mysql.go)
internal/output     table / plain / csv / json rendering
internal/repl       interactive mode (line editing, meta commands, pager)
internal/saved      saved queries: files, settings, parameter rendering
internal/sqlcomplete  SQL tokenizer + context-aware completion (pure, unit tested)
internal/config     connection store
nix/package.nix     the package
nix/module.nix      NixOS module (programs.dbc)
nix/module-test.nix evaluation test for the module (part of nix flake check)
```

### Releases

Publishing a GitHub release runs the "Release builds" workflow
(`.github/workflows/release.yml`). It tests on Windows and Linux, builds the
.deb and .rpm packages (`scripts/build-deb.sh`, `scripts/build-rpm.sh`) and
the Windows zips, and attaches them to the release with a `SHA256SUMS` file.
Started by hand (`gh workflow run release.yml`), it builds
`0.0.0~dev+<commit>` versions and keeps them only as artifacts of the run.

### How a query flows

1. The CLI connects to the socket. If that fails, it starts `dbc daemon run`
   detached (`setsid`) and waits for the socket to appear. A lock file makes
   sure only one daemon wins if several CLIs race.
2. It sends `{op: query, conn, fingerprint, sql}`, **without credentials**.
3. If the daemon already has a session with that fingerprint, it runs the SQL.
   If not, it answers `need_dsn`. The CLI then resolves the password (running
   `password_cmd` if configured) and resends once with the DSN.
4. Values are converted to JSON-safe types in the daemon and rendered by the
   CLI.

### Adding a driver

Implement `driver.Driver` in `internal/driver/<name>.go` and call `Register`
from `init`:

```go
type Driver interface {
    Name() string                    // "postgres"
    SQLDriverName() string           // database/sql name, e.g. "pgx"
    DefaultPort() int
    BuildDSN(c *config.Connection, password string) (string, error)
    Execute(ctx context.Context, conn *sql.Conn, query string) (*protocol.Result, error)
    Catalog(ctx context.Context, conn *sql.Conn) (*protocol.Catalog, error) // for completion
    Dialect() sqlcomplete.Dialect // keywords, functions, identifier quoting
}
```

`driver.ScanResultSet` and `driver.GenericValue` cover the common work. A
basic `Execute` is `QueryContext` followed by a `NextResultSet` loop. A driver
that needs to configure the `*sql.DB` itself can also implement
`driver.Opener` (postgres.go and mysql.go do, for notices and cancellation). Then add the
driver's import, and update `vendorHash`.

## License

MIT. See [LICENSE](LICENSE).
