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

// In MySQL a schema is a database. The catalog lists all databases as
// schemas (so "otherdb." completes), but loads objects only for the current
// one to keep it small.
func (mysqlDriver) Catalog(ctx context.Context, conn *sql.Conn) (*protocol.Catalog, error) {
	cat := &protocol.Catalog{Loaded: time.Now(), Objects: []protocol.Object{}}
	var db sql.NullString
	if err := conn.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&db); err != nil {
		return nil, fmt.Errorf("reading catalog: %w", err)
	}
	cat.Database = db.String
	if db.Valid {
		cat.DefaultSchema = db.String
		cat.SearchPath = []string{db.String}
	}

	rows, err := conn.QueryContext(ctx, "SELECT schema_name FROM information_schema.schemata ORDER BY schema_name")
	if err != nil {
		return nil, fmt.Errorf("reading catalog: %w", err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return nil, err
		}
		cat.Databases = append(cat.Databases, s)
		cat.Schemas = append(cat.Schemas, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !db.Valid {
		return cat, nil
	}

	rows, err = conn.QueryContext(ctx, `
		SELECT t.table_name, t.table_type, c.column_name, c.column_type, c.is_nullable
		FROM information_schema.tables t
		LEFT JOIN information_schema.columns c
		  ON c.table_schema = t.table_schema AND c.table_name = t.table_name
		WHERE t.table_schema = DATABASE()
		ORDER BY t.table_name, c.ordinal_position`)
	if err != nil {
		return nil, fmt.Errorf("reading catalog: %w", err)
	}
	var cur *protocol.Object
	for rows.Next() {
		var name, typ string
		var col, colType, nullable sql.NullString
		if err := rows.Scan(&name, &typ, &col, &colType, &nullable); err != nil {
			rows.Close()
			return nil, err
		}
		if cur == nil || cur.Name != name {
			kind := protocol.KindTable
			if strings.Contains(typ, "VIEW") {
				kind = protocol.KindView
			}
			cat.Objects = append(cat.Objects, protocol.Object{Schema: db.String, Name: name, Kind: kind})
			cur = &cat.Objects[len(cat.Objects)-1]
		}
		if col.Valid {
			cur.Columns = append(cur.Columns, protocol.CatalogColumn{
				Name: col.String, Type: colType.String, Nullable: nullable.String == "YES",
			})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = conn.QueryContext(ctx, `
		SELECT routine_name, routine_type FROM information_schema.routines
		WHERE routine_schema = DATABASE() ORDER BY routine_name`)
	if err != nil {
		return nil, fmt.Errorf("reading catalog: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return nil, err
		}
		kind := protocol.KindFunction
		if typ == "PROCEDURE" {
			kind = protocol.KindProcedure
		}
		cat.Objects = append(cat.Objects, protocol.Object{Schema: db.String, Name: name, Kind: kind})
	}
	return cat, rows.Err()
}

var mysqlDialect = sqlcomplete.Dialect{
	Keywords:         mysqlKeywords,
	Reserved:         mysqlReserved,
	Functions:        mysqlFunctions,
	Quote:            func(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" },
	SystemSchemas:    []string{"information_schema", "mysql", "performance_schema", "sys"},
	Lex:              sqlcomplete.Lex{DoubleQuoteStrings: true, BackslashEscapes: true, HashComments: true},
	DelimiterCommand: true,
}

// Reserved words (MySQL 8.4 / MariaDB) that need quoting as identifiers.
var mysqlReserved = strings.Fields(`
ACCESSIBLE ADD ALL ALTER ANALYZE AND AS ASC ASENSITIVE BEFORE BETWEEN BIGINT BINARY BLOB
BOTH BY CALL CASCADE CASE CHANGE CHAR CHARACTER CHECK COLLATE COLUMN CONDITION CONSTRAINT
CONTINUE CONVERT CREATE CROSS CUBE CUME_DIST CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP
CURRENT_USER CURSOR DATABASE DATABASES DAY_HOUR DAY_MICROSECOND DAY_MINUTE DAY_SECOND DEC
DECIMAL DECLARE DEFAULT DELAYED DELETE DENSE_RANK DESC DESCRIBE DETERMINISTIC DISTINCT
DISTINCTROW DIV DOUBLE DROP DUAL EACH ELSE ELSEIF EMPTY ENCLOSED ESCAPED EXCEPT EXISTS EXIT
EXPLAIN FALSE FETCH FIRST_VALUE FLOAT FOR FORCE FOREIGN FROM FULLTEXT FUNCTION GENERATED GET
GRANT GROUP GROUPING GROUPS HAVING HIGH_PRIORITY HOUR_MICROSECOND HOUR_MINUTE HOUR_SECOND IF
IGNORE IN INDEX INFILE INNER INOUT INSENSITIVE INSERT INT INTEGER INTERSECT INTERVAL INTO
IS ITERATE JOIN JSON_TABLE KEY KEYS KILL LAG LAST_VALUE LATERAL LEAD LEADING LEAVE LEFT
LIKE LIMIT LINEAR LINES LOAD LOCALTIME LOCALTIMESTAMP LOCK LONG LONGBLOB LONGTEXT LOOP
LOW_PRIORITY MATCH MAXVALUE MEDIUMBLOB MEDIUMINT MEDIUMTEXT MIDDLEINT MINUTE_MICROSECOND
MINUTE_SECOND MOD MODIFIES NATURAL NOT NO_WRITE_TO_BINLOG NTH_VALUE NTILE NULL NUMERIC OF ON
OPTIMIZE OPTION OPTIONALLY OR ORDER OUT OUTER OUTFILE OVER PARTITION PERCENT_RANK PRECISION
PRIMARY PROCEDURE PURGE RANGE RANK READ READS REAL RECURSIVE REFERENCES REGEXP RELEASE
RENAME REPEAT REPLACE REQUIRE RESIGNAL RESTRICT RETURN REVOKE RIGHT RLIKE ROW ROWS
ROW_NUMBER SCHEMA SCHEMAS SECOND_MICROSECOND SELECT SENSITIVE SEPARATOR SET SHOW SIGNAL
SMALLINT SPATIAL SPECIFIC SQL SQLEXCEPTION SQLSTATE SQLWARNING SQL_BIG_RESULT
SQL_CALC_FOUND_ROWS SQL_SMALL_RESULT SSL STARTING STORED STRAIGHT_JOIN SYSTEM TABLE
TERMINATED THEN TINYBLOB TINYINT TINYTEXT TO TRAILING TRIGGER TRUE UNDO UNION UNIQUE UNLOCK
UNSIGNED UPDATE USAGE USE USING UTC_DATE UTC_TIME UTC_TIMESTAMP VALUES VARBINARY VARCHAR
VARCHARACTER VARYING VIRTUAL WHEN WHERE WHILE WINDOW WITH WRITE XOR YEAR_MONTH ZEROFILL`)

var mysqlKeywords = append(strings.Fields(`
AFTER ALGORITHM AUTO_INCREMENT BEGIN CHARSET COLUMNS COMMENT COMMIT DATA DEFINER DELIMITER
DO DUPLICATE ENGINE ENGINES ENUM EVENT EVENTS FIELDS FIRST FLUSH FULL GLOBAL HANDLER
INVOKER JSON LAST LOCAL LOGS MODE NAMES OFFSET OPEN PASSWORD PLUGINS PREPARE PRIVILEGES
PROCESSLIST PROFILE QUICK REPEATABLE ROLLBACK SAVEPOINT SECURITY SESSION SHARE SIGNED
START STATUS TABLES TEMPORARY TEXT TIMESTAMP TRANSACTION TRIGGERS TRUNCATE UNKNOWN USER
VARIABLES VIEW WARNINGS WORK`), mysqlReserved...)

var mysqlFunctions = strings.Fields(`
ABS AVG BIT_LENGTH CAST CEIL CHAR_LENGTH COALESCE CONCAT CONCAT_WS CONVERT_TZ COUNT CURDATE
CURTIME DATE DATEDIFF DATE_ADD DATE_FORMAT DATE_SUB DAYOFWEEK EXTRACT FIELD FIND_IN_SET
FLOOR FORMAT FROM_UNIXTIME GREATEST GROUP_CONCAT HEX IFNULL INET_ATON INET_NTOA INSTR
ISNULL JSON_ARRAY JSON_ARRAYAGG JSON_CONTAINS JSON_EXTRACT JSON_OBJECT JSON_OBJECTAGG
JSON_SET JSON_UNQUOTE LAST_INSERT_ID LCASE LEAST LENGTH LOCATE LOWER LPAD LTRIM MAX MD5
MIN MONTH NOW NULLIF RAND REGEXP_REPLACE REGEXP_SUBSTR ROUND RPAD RTRIM SHA2 SIGN
STR_TO_DATE SUBSTRING SUBSTRING_INDEX SUM SYSDATE TIMESTAMPDIFF TRIM TRUNCATE UCASE UNHEX
UNIX_TIMESTAMP UPPER UUID VERSION YEAR`)
