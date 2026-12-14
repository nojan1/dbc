package driver

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// Read-only queries; nothing here may change session state.
const postgresCatalogSQL = `
SELECT current_database(), current_schema();
SELECT unnest(current_schemas(false));
SELECT datname FROM pg_database
WHERE datallowconn AND NOT datistemplate AND has_database_privilege(datname, 'CONNECT')
ORDER BY datname;
SELECT nspname FROM pg_namespace
WHERE nspname !~ '^pg_(toast|temp_|toast_temp_)'
ORDER BY nspname;
SELECT n.nspname, c.relname, c.relkind, a.attname,
       format_type(a.atttypid, a.atttypmod), NOT a.attnotnull
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
WHERE c.relkind IN ('r', 'p', 'f', 'v', 'm')
  AND n.nspname !~ '^pg_(toast|temp_|toast_temp_)'
  AND (n.nspname NOT IN ('pg_catalog', 'information_schema') OR c.relkind IN ('v', 'r'))
ORDER BY n.nspname, c.relname, a.attnum;
SELECT DISTINCT n.nspname, p.proname,
       CASE WHEN p.prokind = 'p' THEN 'procedure'
            WHEN p.proretset THEN 'table function'
            ELSE 'function' END
FROM pg_proc p
JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname !~ '^pg_(toast|temp_|toast_temp_)'
ORDER BY 1, 2;
`

func (d postgresDriver) Catalog(ctx context.Context, conn *sql.Conn) (*protocol.Catalog, error) {
	res, err := d.Execute(ctx, conn, postgresCatalogSQL)
	if err != nil {
		return nil, err
	}
	for _, m := range res.Messages {
		if m.Kind == "error" {
			return nil, fmt.Errorf("reading catalog: %s", m.Text)
		}
	}
	if len(res.Sets) != 6 {
		return nil, fmt.Errorf("reading catalog: expected 6 result sets, got %d", len(res.Sets))
	}
	cat := &protocol.Catalog{Loaded: time.Now(), Objects: []protocol.Object{}}
	if rows := res.Sets[0].Rows; len(rows) > 0 {
		cat.Database = str(rows[0][0])
		cat.DefaultSchema = str(rows[0][1])
	}
	for _, r := range res.Sets[1].Rows {
		cat.SearchPath = append(cat.SearchPath, str(r[0]))
	}
	for _, r := range res.Sets[2].Rows {
		cat.Databases = append(cat.Databases, str(r[0]))
	}
	for _, r := range res.Sets[3].Rows {
		cat.Schemas = append(cat.Schemas, str(r[0]))
	}
	var cur *protocol.Object
	for _, r := range res.Sets[4].Rows {
		schema, name := str(r[0]), str(r[1])
		if cur == nil || cur.Schema != schema || cur.Name != name {
			kind := protocol.KindTable
			if k := str(r[2]); k == "v" || k == "m" {
				kind = protocol.KindView
			}
			cat.Objects = append(cat.Objects, protocol.Object{Schema: schema, Name: name, Kind: kind})
			cur = &cat.Objects[len(cat.Objects)-1]
		}
		if r[3] != nil {
			cur.Columns = append(cur.Columns, protocol.CatalogColumn{
				Name: str(r[3]), Type: str(r[4]), Nullable: r[5] == true,
			})
		}
	}
	for _, r := range res.Sets[5].Rows {
		cat.Objects = append(cat.Objects, protocol.Object{Schema: str(r[0]), Name: str(r[1]), Kind: str(r[2])})
	}
	return cat, nil
}

func (postgresDriver) Dialect() sqlcomplete.Dialect {
	return sqlcomplete.Dialect{
		Keywords:        postgresKeywords,
		Reserved:        postgresReserved,
		Functions:       postgresFunctions,
		Quote:           func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` },
		DefaultSchemas:  []string{"public"},
		SystemSchemas:   []string{"pg_catalog", "information_schema"},
		LowerCaseIdents: true,
		Lex:             sqlcomplete.Lex{DollarQuotes: true},
	}
}

// Reserved key words (PostgreSQL docs, Appendix C) that need quoting when
// used as identifiers.
var postgresReserved = []string{
	"ALL", "ANALYSE", "ANALYZE", "AND", "ANY", "ARRAY", "AS", "ASC", "ASYMMETRIC",
	"AUTHORIZATION", "BINARY", "BOTH", "CASE", "CAST", "CHECK", "COLLATE",
	"COLLATION", "COLUMN", "CONCURRENTLY", "CONSTRAINT", "CREATE", "CROSS",
	"CURRENT_CATALOG", "CURRENT_DATE", "CURRENT_ROLE", "CURRENT_SCHEMA",
	"CURRENT_TIME", "CURRENT_TIMESTAMP", "CURRENT_USER", "DEFAULT", "DEFERRABLE",
	"DESC", "DISTINCT", "DO", "ELSE", "END", "EXCEPT", "FALSE", "FETCH", "FOR",
	"FOREIGN", "FREEZE", "FROM", "FULL", "GRANT", "GROUP", "HAVING", "ILIKE", "IN",
	"INITIALLY", "INNER", "INTERSECT", "INTO", "IS", "ISNULL", "JOIN", "LATERAL",
	"LEADING", "LEFT", "LIKE", "LIMIT", "LOCALTIME", "LOCALTIMESTAMP", "NATURAL",
	"NOT", "NOTNULL", "NULL", "OFFSET", "ON", "ONLY", "OR", "ORDER", "OUTER",
	"OVERLAPS", "PLACING", "PRIMARY", "REFERENCES", "RETURNING", "RIGHT", "SELECT",
	"SESSION_USER", "SIMILAR", "SOME", "SYMMETRIC", "SYSTEM_USER", "TABLE",
	"TABLESAMPLE", "THEN", "TO", "TRAILING", "TRUE", "UNION", "UNIQUE", "USER",
	"USING", "VARIADIC", "VERBOSE", "WHEN", "WHERE", "WINDOW", "WITH",
}

var postgresKeywords = append([]string{
	"ABORT", "ADD", "ALTER", "ALWAYS", "ATTACH", "BEGIN", "BETWEEN", "BY", "CALL",
	"CASCADE", "CHECKPOINT", "CLUSTER", "COMMENT", "COMMIT", "CONFLICT", "COPY",
	"CURSOR", "DATABASE", "DEALLOCATE", "DECLARE", "DELETE", "DETACH", "DISCARD",
	"DOMAIN", "DROP", "EXECUTE", "EXISTS", "EXPLAIN", "EXTENSION", "FILTER",
	"FIRST", "FUNCTION", "GENERATED", "IDENTITY", "IF", "INDEX", "INHERITS",
	"INSERT", "INTERVAL", "LAST", "LISTEN", "LOCK", "MATERIALIZED", "MERGE", "NOTHING",
	"NOTIFY", "NULLS", "OVER", "OWNER", "PARTITION", "PREPARE", "PROCEDURE",
	"RECURSIVE", "REFRESH", "REINDEX", "RELEASE", "RENAME", "REPLACE", "RESET",
	"RESTRICT", "RETURNS", "REVOKE", "ROLE", "ROLLBACK", "ROWS", "SAVEPOINT",
	"SCHEMA", "SEARCH_PATH", "SEQUENCE", "SET", "SHOW", "START", "TEMP",
	"TEMPORARY", "TRANSACTION", "TRIGGER", "TRUNCATE", "TYPE", "UNLOGGED",
	"UPDATE", "VACUUM", "VALUES", "VIEW",
}, postgresReserved...)

var postgresFunctions = []string{
	"abs", "age", "array_agg", "array_length", "array_to_string", "avg", "bool_and",
	"bool_or", "btrim", "ceil", "char_length", "clock_timestamp", "coalesce",
	"concat", "concat_ws", "count", "date_part", "date_trunc", "dense_rank",
	"extract", "first_value", "floor", "format", "gen_random_uuid",
	"generate_series", "greatest", "initcap", "json_agg", "json_build_object",
	"jsonb_agg", "jsonb_build_object", "jsonb_each", "jsonb_array_elements",
	"jsonb_set", "lag", "last_value", "lead", "least", "left", "length", "lower",
	"lpad", "ltrim", "make_date", "max", "md5", "min", "now", "nullif",
	"pg_size_pretty", "pg_total_relation_size", "position", "random", "rank",
	"regexp_match", "regexp_replace", "regexp_split_to_table", "repeat", "replace",
	"right", "round", "row_number", "rpad", "rtrim", "split_part", "string_agg",
	"strpos", "substr", "substring", "sum", "to_char", "to_date", "to_json",
	"to_jsonb", "to_number", "to_timestamp", "trim", "trunc", "unnest", "upper",
}
