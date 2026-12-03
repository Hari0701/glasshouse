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
	// AsOfVersion, when non-nil, means "as the table looked after exactly
	// this many operations" (SELECT ... AS OF VERSION n) — a real
	// historical replay, not a cache. Nil means the current, live state.
	AsOfVersion *int64
}

// ShowVersionStmt (SHOW VERSION) reports the current version — the number
// of insert operations ever durably applied — so a user can know what
// number to pass to AS OF VERSION.
type ShowVersionStmt struct{}

// BeginStmt (BEGIN) opens a transaction: subsequent INSERT/SELECT on this
// connection operate inside it until COMMIT or ROLLBACK (v0.5's "simple
// concurrency model" — only one transaction open at a time, server-wide).
type BeginStmt struct{}

// CommitStmt (COMMIT) durably applies the open transaction's writes as one
// atomic batch.
type CommitStmt struct{}

// RollbackStmt (ROLLBACK) discards the open transaction's writes. Nothing
// durable was ever written, so there is nothing to undo.
type RollbackStmt struct{}

type CreateDatabaseStmt struct {
	Name string
}

type UseStmt struct {
	Database string
}

// TriggerValue is one value in a trigger's INSERT action: either a literal,
// same as a normal INSERT VALUES entry, or a reference to a column of the
// row that just fired the trigger (NEW.<column>).
type TriggerValue struct {
	IsNewRef bool
	Column   string // meaningful when IsNewRef
	Literal  Value  // meaningful when !IsNewRef
}

// Trigger is a parsed (and, once added to the catalog, persisted)
// CREATE TRIGGER <Name> AFTER INSERT ON <Table> INSERT INTO <ActionTable>
// VALUES (...). v0.3.1's stated scope: AFTER INSERT only (no UPDATE/DELETE
// triggers, since this subset has no UPDATE/DELETE yet), and the action is
// always a single INSERT — no multi-statement trigger bodies.
type Trigger struct {
	Name         string
	Table        string
	ActionTable  string
	ActionValues []TriggerValue
}

type CreateTriggerStmt struct {
	Trigger
}

func (CreateTableStmt) isStatement()    {}
func (InsertStmt) isStatement()         {}
func (SelectStmt) isStatement()         {}
func (CreateDatabaseStmt) isStatement() {}
func (UseStmt) isStatement()            {}
func (CreateTriggerStmt) isStatement()  {}
func (ShowVersionStmt) isStatement()    {}
func (BeginStmt) isStatement()          {}
func (CommitStmt) isStatement()         {}
func (RollbackStmt) isStatement()       {}
