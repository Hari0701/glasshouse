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

func TestParseRejectsUnterminatedString(t *testing.T) {
	_, err := Parse("INSERT INTO t VALUES (1, 'oops)")
	if err == nil {
		t.Fatal("expected an error for an unterminated string literal")
	}
}
