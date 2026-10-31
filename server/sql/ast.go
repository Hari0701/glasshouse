package sql

// ColumnType is one of the two types this small subset supports. Anything
// richer (FLOAT, DATE, ...) is real future work.
type ColumnType int

const (
	ColInteger ColumnType = iota
	ColText
)

func (t ColumnType) String() string {
	if t == ColInteger {
		return "INTEGER"
	}
	return "TEXT"
}

type ColumnDef struct {
	Name string
	Type ColumnType
}

// Value is a parsed literal: exactly one of Int/Str is meaningful, selected
// by IsInt.
type Value struct {
	IsInt bool
	Int   int64
	Str   string
}

// Statement is implemented by every statement type this subset parses.
type Statement interface {
	isStatement()
}

type CreateTableStmt struct {
	Table   string
	Columns []ColumnDef // Columns[0] is always the primary key (v0.3 rule, stated in engine.go)
}

type InsertStmt struct {
	Table  string
	Values []Value
}

// WhereClause is `column = value`. Equality only, and at most one clause —
// v0.3's stated scope (see the package doc comment in lexer.go).
type WhereClause struct {
	Column string
	Value  Value
}

type SelectStmt struct {
	Table string
	Where *WhereClause // nil means no WHERE clause (full scan)
}

func (CreateTableStmt) isStatement() {}
func (InsertStmt) isStatement()      {}
func (SelectStmt) isStatement()      {}
