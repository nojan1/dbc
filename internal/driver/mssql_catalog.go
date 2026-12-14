package driver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nojan1/dbc/internal/protocol"
	"github.com/nojan1/dbc/internal/sqlcomplete"
)

// Note: no SET statements here; they would leak into the user's session.
const mssqlCatalogSQL = `
SELECT DB_NAME(), SCHEMA_NAME();
SELECT name FROM sys.databases WHERE HAS_DBACCESS(name) = 1 ORDER BY name;
SELECT name FROM sys.schemas WHERE schema_id < 16384 ORDER BY name;
SELECT s.name, o.name, o.type, c.name, TYPE_NAME(c.user_type_id),
       c.max_length, c.precision, c.scale, c.is_nullable
FROM sys.all_objects o
JOIN sys.schemas s ON s.schema_id = o.schema_id
LEFT JOIN sys.all_columns c ON c.object_id = o.object_id AND o.type IN ('U', 'V', 'IF', 'TF')
WHERE (o.is_ms_shipped = 0 AND o.type IN ('U', 'V', 'P', 'FN', 'IF', 'TF'))
   OR (s.name IN ('sys', 'INFORMATION_SCHEMA') AND o.type = 'V')
ORDER BY s.name, o.name, c.column_id;
`

func (d mssqlDriver) Catalog(ctx context.Context, conn *sql.Conn) (*protocol.Catalog, error) {
	res, err := d.Execute(ctx, conn, mssqlCatalogSQL)
	if err != nil {
		return nil, err
	}
	for _, m := range res.Messages {
		if m.Kind == "error" {
			return nil, fmt.Errorf("reading catalog: %s", m.Text)
		}
	}
	if len(res.Sets) != 4 {
		return nil, fmt.Errorf("reading catalog: expected 4 result sets, got %d", len(res.Sets))
	}
	cat := &protocol.Catalog{Loaded: time.Now(), Objects: []protocol.Object{}}
	if rows := res.Sets[0].Rows; len(rows) > 0 {
		cat.Database = str(rows[0][0])
		cat.DefaultSchema = str(rows[0][1])
	}
	for _, r := range res.Sets[1].Rows {
		cat.Databases = append(cat.Databases, str(r[0]))
	}
	for _, r := range res.Sets[2].Rows {
		cat.Schemas = append(cat.Schemas, str(r[0]))
	}
	var cur *protocol.Object
	for _, r := range res.Sets[3].Rows {
		schema, name := str(r[0]), str(r[1])
		if cur == nil || cur.Schema != schema || cur.Name != name {
			cat.Objects = append(cat.Objects, protocol.Object{
				Schema: schema, Name: name, Kind: mssqlKind(strings.TrimSpace(str(r[2]))),
			})
			cur = &cat.Objects[len(cat.Objects)-1]
		}
		if r[3] != nil {
			cur.Columns = append(cur.Columns, protocol.CatalogColumn{
				Name:     str(r[3]),
				Type:     mssqlTypeName(str(r[4]), num(r[5]), num(r[6]), num(r[7])),
				Nullable: r[8] == true,
			})
		}
	}
	return cat, nil
}

func mssqlKind(t string) string {
	switch t {
	case "U":
		return protocol.KindTable
	case "V":
		return protocol.KindView
	case "P":
		return protocol.KindProcedure
	case "FN":
		return protocol.KindFunction
	default:
		return protocol.KindTableFunction
	}
}

func mssqlTypeName(t string, maxLen, precision, scale int64) string {
	switch t {
	case "varchar", "char", "varbinary", "binary":
		if maxLen == -1 {
			return t + "(max)"
		}
		return fmt.Sprintf("%s(%d)", t, maxLen)
	case "nvarchar", "nchar":
		if maxLen == -1 {
			return t + "(max)"
		}
		return fmt.Sprintf("%s(%d)", t, maxLen/2)
	case "decimal", "numeric":
		return fmt.Sprintf("%s(%d,%d)", t, precision, scale)
	}
	return t
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

func num(v any) int64 {
	if n, ok := v.(json.Number); ok {
		i, _ := n.Int64()
		return i
	}
	return 0
}

func (mssqlDriver) Dialect() sqlcomplete.Dialect {
	return sqlcomplete.Dialect{
		Keywords:         mssqlKeywords,
		Functions:        mssqlFunctions,
		Quote:            func(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" },
		BatchSeparator:   "GO",
		DefaultSchemas:   []string{"dbo"},
		SystemSchemas:    []string{"sys", "INFORMATION_SCHEMA"},
		QualifyFunctions: true,
		Lex:              sqlcomplete.Lex{Brackets: true},
	}
}

var mssqlKeywords = strings.Fields(`
ADD ALL ALTER AND ANY APPLY AS ASC AUTHORIZATION BACKUP BEGIN BETWEEN BREAK BROWSE
BULK BY CASCADE CASE CATCH CHECK CHECKPOINT CLOSE CLUSTERED COALESCE COLLATE COLUMN
COMMIT COMPUTE CONSTRAINT CONTAINS CONTINUE CONVERT CREATE CROSS CURRENT CURSOR
DATABASE DBCC DEALLOCATE DECLARE DEFAULT DELETE DENY DESC DISTINCT DISTRIBUTED DROP
ELSE END ERRLVL ESCAPE EXCEPT EXEC EXECUTE EXISTS EXIT EXTERNAL FETCH FILE
FILLFACTOR FIRST FOR FOREIGN FREETEXT FROM FULL FUNCTION GOTO GRANT GROUP HAVING
HOLDLOCK IDENTITY IDENTITY_INSERT IF IN INDEX INNER INSERT INTERSECT INTO IS JOIN
KEY KILL LEFT LIKE LINENO MATCHED MERGE NATIONAL NEXT NOCHECK NOCOUNT NOLOCK
NONCLUSTERED NOT NULL NULLIF OF OFF OFFSET ON ONLY OPEN OPTION OR ORDER OUTER OUTPUT
OVER PARTITION PERCENT PIVOT PLAN PRIMARY PRINT PROC PROCEDURE PUBLIC RAISERROR READ
RECONFIGURE REFERENCES REPLICATION RESTORE RESTRICT RETURN RETURNS REVERT REVOKE
RIGHT ROLLBACK ROWCOUNT ROWS RULE SAVE SCHEMA SELECT SET SETUSER SHUTDOWN SOME
STATISTICS TABLE TABLESAMPLE TEXTSIZE THEN THROW TO TOP TRAN TRANSACTION TRIGGER
TRUNCATE TRY UNION UNIQUE UNPIVOT UPDATE USE USER VALUES VARYING VIEW WAITFOR WHEN
WHERE WHILE WITH WITHIN XACT_ABORT
`)

var mssqlFunctions = strings.Fields(`
ABS AVG CAST CEILING CHARINDEX CHOOSE CONCAT CONCAT_WS COUNT COUNT_BIG
CURRENT_TIMESTAMP DATALENGTH DATEADD DATEDIFF DATEDIFF_BIG DATEFROMPARTS DATENAME
DATEPART DAY DB_ID DB_NAME DENSE_RANK EOMONTH FIRST_VALUE FLOOR FORMAT GETDATE
GETUTCDATE HOST_NAME IIF ISJSON ISNULL ISNUMERIC JSON_QUERY JSON_VALUE LAG LAST_VALUE
LEAD LEN LOWER LTRIM MAX MIN MONTH NEWID NTILE OBJECT_ID OBJECT_NAME OPENJSON
PATINDEX POWER QUOTENAME RAND RANK REPLACE REPLICATE REVERSE ROUND ROW_NUMBER RTRIM
SCHEMA_NAME SCOPE_IDENTITY SIGN SQRT STR STRING_AGG STRING_SPLIT STUFF SUBSTRING SUM
SUSER_SNAME SYSDATETIME SYSDATETIMEOFFSET SYSUTCDATETIME TRANSLATE TRIM TRY_CAST
TRY_CONVERT TRY_PARSE UPPER YEAR
`)
