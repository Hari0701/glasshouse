package sql

import "testing"

func TestParseCreateTable(t *testing.T) {
	stmt, err := Parse("CREATE TABLE users (id INTEGER, name TEXT)")
	if err != nil {
		t.Fatal(err)
	}
	ct, ok := stmt.(CreateTableStmt)
	if !ok {
		t.Fatalf("expected CreateTableStmt, got %T", stmt)
	}
	if ct.Table != "users" {
		t.Fatalf("expected table 'users', got %q", ct.Table)
	}
	if len(ct.Columns) != 2 {
		t.Fatalf("expected 2 columns, got %d", len(ct.Columns))
	}
	if ct.Columns[0].Name != "id" || ct.Columns[0].Type != ColInteger {
		t.Fatalf("expected id INTEGER as first column, got %+v", ct.Columns[0])
	}
	if ct.Columns[1].Name != "name" || ct.Columns[1].Type != ColText {
		t.Fatalf("expected name TEXT as second column, got %+v", ct.Columns[1])
	}
}

func TestCreateTableRejectsNonIntegerPrimaryKey(t *testing.T) {
	_, err := Parse("CREATE TABLE users (name TEXT, id INTEGER)")
	if err == nil {
		t.Fatal("expected an error: the first column must be INTEGER (the primary key)")
	}
}

func TestParseInsert(t *testing.T) {
	stmt, err := Parse("INSERT INTO users VALUES (1, 'hariharan')")
	if err != nil {
		t.Fatal(err)
	}
	ins, ok := stmt.(InsertStmt)
	if !ok {
		t.Fatalf("expected InsertStmt, got %T", stmt)
	}
	if ins.Table != "users" {
		t.Fatalf("expected table 'users', got %q", ins.Table)
	}
	if len(ins.Values) != 2 || !ins.Values[0].IsInt || ins.Values[0].Int != 1 {
		t.Fatalf("expected first value int 1, got %+v", ins.Values)
	}
	if ins.Values[1].IsInt || ins.Values[1].Str != "hariharan" {
		t.Fatalf("expected second value string 'hariharan', got %+v", ins.Values[1])
	}
}

func TestParseInsertEscapedQuote(t *testing.T) {
	stmt, err := Parse("INSERT INTO users VALUES (1, 'it''s here')")
	if err != nil {
		t.Fatal(err)
	}
	ins := stmt.(InsertStmt)
	if ins.Values[1].Str != "it's here" {
		t.Fatalf("expected escaped quote to decode to \"it's here\", got %q", ins.Values[1].Str)
	}
}

func TestParseSelectStar(t *testing.T) {
	stmt, err := Parse("SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	sel, ok := stmt.(SelectStmt)
	if !ok {
		t.Fatalf("expected SelectStmt, got %T", stmt)
	}
	if sel.Table != "users" || sel.Where != nil {
		t.Fatalf("expected no WHERE clause, got %+v", sel)
	}
}

func TestParseSelectWithWhere(t *testing.T) {
	stmt, err := Parse("SELECT * FROM users WHERE id = 42")
	if err != nil {
		t.Fatal(err)
	}
	sel := stmt.(SelectStmt)
	if sel.Where == nil {
		t.Fatal("expected a WHERE clause")
	}
	if sel.Where.Column != "id" || !sel.Where.Value.IsInt || sel.Where.Value.Int != 42 {
		t.Fatalf("expected WHERE id = 42, got %+v", sel.Where)
	}
}

func TestParseSelectWithStringWhere(t *testing.T) {
	stmt, err := Parse("SELECT * FROM users WHERE name = 'bob'")
	if err != nil {
		t.Fatal(err)
	}
	sel := stmt.(SelectStmt)
	if sel.Where.Column != "name" || sel.Where.Value.IsInt || sel.Where.Value.Str != "bob" {
		t.Fatalf("expected WHERE name = 'bob', got %+v", sel.Where)
	}
}

func TestParseIsCaseInsensitiveForKeywords(t *testing.T) {
	_, err := Parse("select * from users where id = 1")
	if err != nil {
		t.Fatalf("expected lowercase keywords to parse, got error: %v", err)
	}
}

func TestParseRejectsUnsupportedStatement(t *testing.T) {
	_, err := Parse("DELETE FROM users")
	if err == nil {
		t.Fatal("expected an error: DELETE is not in v0.3's subset")
	}
}

func TestParseRejectsTrailingGarbage(t *testing.T) {
	_, err := Parse("SELECT * FROM users garbage")
	if err == nil {
		t.Fatal("expected an error for trailing input after a complete statement")
	}
}

func TestParseTrailingSemicolonIsOptionalAndAllowed(t *testing.T) {
	_, err := Parse("SELECT * FROM users;")
	if err != nil {
		t.Fatalf("expected trailing ';' to be accepted, got %v", err)
	}
}

func TestParseCreateDatabase(t *testing.T) {
	stmt, err := Parse("CREATE DATABASE shop")
	if err != nil {
		t.Fatal(err)
	}
	cd, ok := stmt.(CreateDatabaseStmt)
	if !ok {
		t.Fatalf("expected CreateDatabaseStmt, got %T", stmt)
	}
	if cd.Name != "shop" {
		t.Fatalf("expected database 'shop', got %q", cd.Name)
	}
}

func TestParseUse(t *testing.T) {
	stmt, err := Parse("USE shop")
	if err != nil {
		t.Fatal(err)
	}
	u, ok := stmt.(UseStmt)
	if !ok {
		t.Fatalf("expected UseStmt, got %T", stmt)
	}
	if u.Database != "shop" {
		t.Fatalf("expected database 'shop', got %q", u.Database)
	}
}

func TestParseCreateTrigger(t *testing.T) {
	stmt, err := Parse("CREATE TRIGGER log_insert AFTER INSERT ON accounts INSERT INTO audit_log VALUES (NEW.id, NEW.name)")
	if err != nil {
		t.Fatal(err)
	}
	trig, ok := stmt.(CreateTriggerStmt)
	if !ok {
		t.Fatalf("expected CreateTriggerStmt, got %T", stmt)
	}
	if trig.Name != "log_insert" || trig.Table != "accounts" || trig.ActionTable != "audit_log" {
		t.Fatalf("unexpected trigger fields: %+v", trig.Trigger)
	}
	if len(trig.ActionValues) != 2 {
		t.Fatalf("expected 2 action values, got %d", len(trig.ActionValues))
	}
	if !trig.ActionValues[0].IsNewRef || trig.ActionValues[0].Column != "id" {
		t.Fatalf("expected first value NEW.id, got %+v", trig.ActionValues[0])
	}
	if !trig.ActionValues[1].IsNewRef || trig.ActionValues[1].Column != "name" {
		t.Fatalf("expected second value NEW.name, got %+v", trig.ActionValues[1])
	}
}

func TestParseCreateTriggerAcceptsLiteralsMixedWithNewRefs(t *testing.T) {
	stmt, err := Parse("CREATE TRIGGER t AFTER INSERT ON a INSERT INTO b VALUES (1, NEW.name)")
	if err != nil {
		t.Fatal(err)
	}
	trig := stmt.(CreateTriggerStmt)
	if trig.ActionValues[0].IsNewRef || trig.ActionValues[0].Literal.Int != 1 {
		t.Fatalf("expected first value literal 1, got %+v", trig.ActionValues[0])
	}
}

func TestParseShowVersion(t *testing.T) {
	stmt, err := Parse("SHOW VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := stmt.(ShowVersionStmt); !ok {
		t.Fatalf("expected ShowVersionStmt, got %T", stmt)
	}
}

func TestParseSelectAsOfVersion(t *testing.T) {
	stmt, err := Parse("SELECT * FROM users AS OF VERSION 3")
	if err != nil {
		t.Fatal(err)
	}
	sel := stmt.(SelectStmt)
	if sel.AsOfVersion == nil || *sel.AsOfVersion != 3 {
		t.Fatalf("expected AsOfVersion=3, got %+v", sel.AsOfVersion)
	}
}

func TestParseSelectAsOfVersionWithWhere(t *testing.T) {
	stmt, err := Parse("SELECT * FROM users AS OF VERSION 2 WHERE id = 1")
	if err != nil {
		t.Fatal(err)
	}
	sel := stmt.(SelectStmt)
	if sel.AsOfVersion == nil || *sel.AsOfVersion != 2 {
		t.Fatalf("expected AsOfVersion=2, got %+v", sel.AsOfVersion)
	}
	if sel.Where == nil || sel.Where.Column != "id" {
		t.Fatalf("expected a WHERE clause to still parse after AS OF VERSION, got %+v", sel.Where)
	}
}

func TestParseBeginCommitRollback(t *testing.T) {
	for src, want := range map[string]Statement{
		"BEGIN":    BeginStmt{},
		"COMMIT":   CommitStmt{},
		"ROLLBACK": RollbackStmt{},
	} {
		stmt, err := Parse(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if stmt != want {
			t.Fatalf("%s: expected %T, got %T", src, want, stmt)
		}
	}
}

func TestParseRejectsUnterminatedString(t *testing.T) {
	_, err := Parse("INSERT INTO t VALUES (1, 'oops)")
	if err == nil {
		t.Fatal("expected an error for an unterminated string literal")
	}
}
