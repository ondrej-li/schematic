package introspect_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/snapshot"
)

func TestDetectDialectAndDSNNormalization(t *testing.T) {
	cases := []struct {
		dsn  string
		want snapshot.Dialect
	}{
		{"postgres://user:pass@localhost:5432/app", snapshot.DialectPostgres},
		{"postgresql://localhost/app", snapshot.DialectPostgres},
		{"host=localhost dbname=app", snapshot.DialectPostgres},
		{"mysql://root:secret@127.0.0.1:3306/app", snapshot.DialectMySQL},
		{"root:secret@tcp(127.0.0.1:3306)/app", snapshot.DialectMySQL},
		{"sqlite:///tmp/test.db", snapshot.DialectSQLite},
		{"sqlite3://./dev.sqlite", snapshot.DialectSQLite},
		{":memory:", snapshot.DialectSQLite},
		{"/tmp/app.sqlite3", snapshot.DialectSQLite},
	}
	for _, tc := range cases {
		got, err := introspect.DetectDialect(tc.dsn)
		if err != nil {
			t.Fatalf("DetectDialect(%q) error: %v", tc.dsn, err)
		}
		if got != tc.want {
			t.Fatalf("DetectDialect(%q) = %q, want %q", tc.dsn, got, tc.want)
		}
	}

	gotMySQL := introspect.NormalizeMySQLDSN("mysql://root:pass@127.0.0.1/mydb?parseTime=true")
	wantMySQL := "root:pass@tcp(127.0.0.1:3306)/mydb?parseTime=true"
	if gotMySQL != wantMySQL {
		t.Fatalf("NormalizeMySQLDSN = %q, want %q", gotMySQL, wantMySQL)
	}
	if gotSQLite := introspect.NormalizeSQLiteDSN("sqlite:///tmp/foo.db"); gotSQLite != "/tmp/foo.db" {
		t.Fatalf("NormalizeSQLiteDSN = %q, want /tmp/foo.db", gotSQLite)
	}
}

func TestSQLiteLiveIntrospection(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	const ddl = `
PRAGMA foreign_keys = ON;
CREATE TABLE users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	email TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'active',
	CONSTRAINT uq_users_email UNIQUE (email),
	CONSTRAINT chk_users_status_enum CHECK (status IN ('active', 'disabled'))
);
CREATE TABLE posts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL,
	title TEXT NOT NULL,
	published INTEGER NOT NULL DEFAULT 0,
	CONSTRAINT fk_posts_user_id FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
);
CREATE INDEX idx_posts_published ON posts (user_id) WHERE (published = 1);
CREATE TRIGGER trg_posts_touch AFTER UPDATE ON posts FOR EACH ROW BEGIN SELECT 1; END;
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatalf("seed sqlite schema: %v", err)
	}

	snap, err := introspect.FromDSN(context.Background(), "sqlite://"+dbPath, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("FromDSN sqlite failed: %v", err)
	}
	if snap.Dialect != snapshot.DialectSQLite {
		t.Fatalf("expected dialect sqlite, got %q", snap.Dialect)
	}
	if len(snap.Tables) != 2 {
		t.Fatalf("expected 2 tables, got %d", len(snap.Tables))
	}

	users := snap.FindTable("users")
	if users == nil {
		t.Fatal("expected users table")
	}
	idCol := users.FindColumn("id")
	if idCol == nil || !idCol.PrimaryKey || !idCol.AutoIncrement {
		t.Fatalf("expected id PK+AutoIncrement, got %+v", idCol)
	}
	var foundUnique, foundCheck bool
	for _, c := range users.Constraints {
		if c.Type == snapshot.ConstraintUnique && c.Name == "uq_users_email" {
			foundUnique = true
		}
		if c.Type == snapshot.ConstraintCheck && c.Name == "chk_users_status_enum" && c.Expression == "status IN ('active', 'disabled')" {
			foundCheck = true
		}
	}
	if !foundUnique || !foundCheck {
		t.Fatalf("expected unique and check constraints on users, got %+v", users.Constraints)
	}

	posts := snap.FindTable("posts")
	if posts == nil {
		t.Fatal("expected posts table")
	}
	var foundFK bool
	for _, c := range posts.Constraints {
		if c.Type == snapshot.ConstraintForeignKey && c.RefTable == "users" && c.OnDelete == "CASCADE" {
			foundFK = true
		}
	}
	if !foundFK {
		t.Fatalf("expected FK on posts, got %+v", posts.Constraints)
	}
	if len(posts.Indexes) != 1 || posts.Indexes[0].Name != "idx_posts_published" || posts.Indexes[0].Where != "published = 1" {
		t.Fatalf("expected partial index on posts, got %+v", posts.Indexes)
	}
	if len(posts.Triggers) != 1 || posts.Triggers[0].Name != "trg_posts_touch" {
		t.Fatalf("expected trigger on posts, got %+v", posts.Triggers)
	}
}
