package driver

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nojan1/dbc/internal/config"
)

type pm = map[string]string

func TestParseConnString(t *testing.T) {
	cases := []struct {
		in, hint string
		want     config.Connection
	}{
		// PostgreSQL
		{"postgres://app:p%40ss@db.example.com:6543/shop?sslmode=require", "",
			config.Connection{Driver: "postgres", Host: "db.example.com", Port: 6543, User: "app", Password: "p@ss", Database: "shop", Params: pm{"sslmode": "require"}}},
		{"postgresql://db/shop", "",
			config.Connection{Driver: "postgres", Host: "db", Database: "shop"}},
		{"postgresql:///shop?host=/run/postgresql&user=me", "",
			config.Connection{Driver: "postgres", Host: "/run/postgresql", User: "me", Database: "shop"}},
		{"jdbc:postgresql://db:5432/shop?user=u&password=pw", "",
			config.Connection{Driver: "postgres", Host: "db", Port: 5432, User: "u", Password: "pw", Database: "shop"}},
		{"host=localhost port=5433 dbname=my\\ db user=u password='it\\'s; x' sslmode=disable", "",
			config.Connection{Driver: "postgres", Host: "localhost", Port: 5433, User: "u", Password: "it's; x", Database: "my db", Params: pm{"sslmode": "disable"}}},
		{"postgres://[::1]:5432/x", "pg",
			config.Connection{Driver: "postgres", Host: "::1", Port: 5432, Database: "x"}},
		// MySQL
		{"mysql://root:secret@127.0.0.1:3307/app?tls=true", "",
			config.Connection{Driver: "mysql", Host: "127.0.0.1", Port: 3307, User: "root", Password: "secret", Database: "app", Params: pm{"tls": "true"}}},
		{"mariadb://db/app", "",
			config.Connection{Driver: "mysql", Host: "db", Database: "app"}},
		{"root:p@ss:w/rd@tcp(db:3306)/app?parseTime=true", "",
			config.Connection{Driver: "mysql", Host: "db", Port: 3306, User: "root", Password: "p@ss:w/rd", Database: "app", Params: pm{"parseTime": "true"}}},
		{"me@unix(/run/mysqld/mysqld.sock)/app", "",
			config.Connection{Driver: "mysql", Host: "/run/mysqld/mysqld.sock", User: "me", Database: "app"}},
		{"root@/app", "mysql",
			config.Connection{Driver: "mysql", User: "root", Database: "app"}},
		// SQL Server
		{"sqlserver://sa:secret@sql1:1433/SQLEXPRESS?database=Shop&encrypt=disable", "",
			config.Connection{Driver: "mssql", Host: `sql1\SQLEXPRESS`, Port: 1433, User: "sa", Password: "secret", Database: "Shop", Params: pm{"encrypt": "disable"}}},
		{"Server=tcp:sql1.example.com,1433;Initial Catalog=Shop;Persist Security Info=False;User ID=app;Password=\"a;b\"\"c\";Encrypt=True;", "",
			config.Connection{Driver: "mssql", Host: "sql1.example.com", Port: 1433, User: "app", Password: `a;b"c`, Database: "Shop", Params: pm{"Persist Security Info": "False", "Encrypt": "True"}}},
		{`Data Source=.\SQLEXPRESS;Database=Shop;UID=sa;PWD={x}}y}`, "",
			config.Connection{Driver: "mssql", Host: `localhost\SQLEXPRESS`, User: "sa", Password: "x}y", Database: "Shop"}},
		{"jdbc:sqlserver://sql1:1433;databaseName=Shop;user=sa;password=pw;encrypt=false", "",
			config.Connection{Driver: "mssql", Host: "sql1", Port: 1433, User: "sa", Password: "pw", Database: "Shop", Params: pm{"encrypt": "false"}}},
	}
	for _, tc := range cases {
		got, err := ParseConnString(tc.in, tc.hint)
		if err != nil {
			t.Errorf("%s: %v", tc.in, err)
			continue
		}
		if !reflect.DeepEqual(*got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.in, *got, tc.want)
			continue
		}
		// The result must be usable.
		d, _ := Get(got.Driver)
		if _, err := d.BuildDSN(got, got.Password); err != nil {
			t.Errorf("%s: BuildDSN: %v", tc.in, err)
		}
	}
}

func TestParseConnStringErrors(t *testing.T) {
	cases := map[string]string{
		"db.example.com":                "cannot tell",
		"postgres://u:pa#ss@h/db":       "'#'",
		"postgres://h1,h2/db":           "multiple hosts",
		"mysql://h/db|postgres":         "connection string is for mysql, not postgres",
		"Server=h,port;Database=x":      "invalid port",
		"host=h password='unterminated": "unterminated",
		"oracle://scott:tiger@h/orcl":   "cannot tell",
		"user:pw@pipe(x)/db":            "",
	}
	for in, want := range cases {
		s, hint, _ := strings.Cut(in, "|")
		_, err := ParseConnString(s, hint)
		if want == "" {
			continue // only must not panic
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want error containing %q", in, err, want)
		}
	}
}
