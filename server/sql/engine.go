package sql

import (
	"context"
	"fmt"
	"sync"
)

// Entry is one key/value pair from a Range call. Defined here, in sql/, so
// that the server package's own Entry type can be a plain alias to this one
// (see server/client.go) — keeping exactly one definition, not two
// structurally-identical-but-distinct types that Go would treat as
// incompatible for interface satisfaction.
type Entry struct {
	Key   uint64
	Value []byte
}

// Store is the subset of *server.Client the engine needs. Defined here (not
// imported from the server package) so sql/ has no dependency on the gRPC
// client — this package only knows SQL and row encoding, not how rows get
// stored. server.Client satisfies this interface (see server/client.go).
type Store interface {
	Insert(ctx context.Context, key uint64, value []byte) error
	Get(ctx context.Context, key uint64) (value []byte, found bool, err error)
	Range(ctx context.Context, startKey, endKey uint64) ([]Entry, error)
	// GetAsOf/RangeAsOf/CurrentVersion back SELECT ... AS OF VERSION n: a
	// real historical replay on the storage side (see
	// storage/src/db.rs's Database::as_of), not a cache.
	GetAsOf(ctx context.Context, key, version uint64) (value []byte, found bool, err error)
	RangeAsOf(ctx context.Context, startKey, endKey, version uint64) ([]Entry, error)
	CurrentVersion(ctx context.Context) (uint64, error)
}

// ExplainTrace is attached to every SELECT result — v0.3's "every result
// carries an explain trace" requirement. Steps are plain-English, in the
// order the planner actually took them; this is deliberately readable over
// being a rich structured plan tree, since the dashboard's whole point is
// showing a human why a query returned what it did.
type ExplainTrace struct {
	Steps        []string
	RowsExamined int
	RowsReturned int
}

// QueryResult is what Execute returns for any statement. Columns/Rows are
// only populated for SELECT; Trace is only populated for SELECT (everything
// else has nothing to explain — only SELECT chooses between a scan and an
// index lookup).
type QueryResult struct {
	Message string
	Columns []string
	Rows    [][]Value
	Trace   *ExplainTrace
}

// Engine holds the one open connection's current database (set by USE),
// like a real SQL client session — CREATE TABLE/INSERT/SELECT all operate
// inside whichever database was last selected. There is deliberately no
// per-request database argument: a real client picks a database once with
// USE and stays there, the same session model Postgres/MySQL clients use.
//
// currentDB is guarded by a mutex since the HTTP API (server/httpapi) can
// serve concurrent requests against one *Engine; this does not make the
// engine safe for concurrent *writers* in general (no row-level or
// table-level locking exists yet — a stated gap, not hidden).
type Engine struct {
	catalog *Catalog
	store   Store

	mu        sync.Mutex
	currentDB string
}

func NewEngine(catalog *Catalog, store Store) *Engine {
	return &Engine{catalog: catalog, store: store}
}

func (e *Engine) Execute(ctx context.Context, src string) (*QueryResult, error) {
	stmt, err := Parse(src)
	if err != nil {
		return nil, fmt.Errorf("parse error: %w", err)
	}
	switch s := stmt.(type) {
	case CreateDatabaseStmt:
		return e.execCreateDatabase(s)
	case UseStmt:
		return e.execUse(s)
	case CreateTableStmt:
		return e.execCreateTable(s)
	case CreateTriggerStmt:
		return e.execCreateTrigger(s)
	case InsertStmt:
		return e.execInsert(ctx, s)
	case SelectStmt:
		return e.execSelect(ctx, s)
	case ShowVersionStmt:
		return e.execShowVersion(ctx)
	default:
		return nil, fmt.Errorf("internal error: unhandled statement type %T", stmt)
	}
}

func (e *Engine) requireDB() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.currentDB == "" {
		return "", fmt.Errorf("no database selected: run USE <database> first")
	}
	return e.currentDB, nil
}

func (e *Engine) execCreateDatabase(s CreateDatabaseStmt) (*QueryResult, error) {
	if _, err := e.catalog.CreateDatabase(s.Name); err != nil {
		return nil, err
	}
	return &QueryResult{Message: fmt.Sprintf("database %q created", s.Name)}, nil
}

func (e *Engine) execUse(s UseStmt) (*QueryResult, error) {
	if _, err := e.catalog.Database(s.Database); err != nil {
		return nil, err
	}
	e.mu.Lock()
	e.currentDB = s.Database
	e.mu.Unlock()
	return &QueryResult{Message: fmt.Sprintf("using database %q", s.Database)}, nil
}

func (e *Engine) execShowVersion(ctx context.Context) (*QueryResult, error) {
	v, err := e.store.CurrentVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("storage CurrentVersion failed: %w", err)
	}
	return &QueryResult{Message: fmt.Sprintf("current version: %d", v)}, nil
}

func (e *Engine) execCreateTable(s CreateTableStmt) (*QueryResult, error) {
	dbName, err := e.requireDB()
	if err != nil {
		return nil, err
	}
	if _, err := e.catalog.CreateTable(dbName, s.Table, s.Columns); err != nil {
		return nil, err
	}
	return &QueryResult{Message: fmt.Sprintf("table %q created", s.Table)}, nil
}

func (e *Engine) execCreateTrigger(s CreateTriggerStmt) (*QueryResult, error) {
	dbName, err := e.requireDB()
	if err != nil {
		return nil, err
	}
	// Validate the action table exists and every NEW.col reference names a
	// real column on the firing table, at CREATE TRIGGER time — not lazily
	// discovered the first time the trigger fires.
	sourceInfo, err := e.catalog.Table(dbName, s.Table)
	if err != nil {
		return nil, err
	}
	if _, err := e.catalog.Table(dbName, s.ActionTable); err != nil {
		return nil, fmt.Errorf("trigger action table: %w", err)
	}
	for _, v := range s.ActionValues {
		if !v.IsNewRef {
			continue
		}
		found := false
		for _, c := range sourceInfo.Columns {
			if c.Name == v.Column {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("trigger %q references NEW.%s, but table %q has no such column", s.Name, v.Column, s.Table)
		}
	}
	trig := s.Trigger
	if err := e.catalog.AddTrigger(dbName, s.Table, &trig); err != nil {
		return nil, err
	}
	return &QueryResult{Message: fmt.Sprintf("trigger %q created on %q", s.Name, s.Table)}, nil
}

func (e *Engine) execInsert(ctx context.Context, s InsertStmt) (*QueryResult, error) {
	dbName, err := e.requireDB()
	if err != nil {
		return nil, err
	}
	if err := e.insertRow(ctx, dbName, s.Table, s.Values); err != nil {
		return nil, err
	}
	return &QueryResult{Message: "1 row inserted"}, nil
}

// insertRow is the shared path for a user's INSERT and for a trigger's
// cascaded INSERT action — both need the identical validate/encode/dedupe
// logic, and both must fire any further AFTER INSERT triggers registered on
// the table they wrote to (so trigger chains work, not just one level).
func (e *Engine) insertRow(ctx context.Context, dbName, table string, values []Value) error {
	info, err := e.catalog.Table(dbName, table)
	if err != nil {
		return err
	}
	if len(values) != len(info.Columns) {
		return fmt.Errorf("table %q has %d columns, but INSERT supplied %d values", table, len(info.Columns), len(values))
	}
	// The parser already guarantees column[0] (the primary key) is INTEGER;
	// the first value must match that at insert time too.
	if !values[0].IsInt {
		return fmt.Errorf("primary key column %q is INTEGER, got a string value", info.Columns[0].Name)
	}
	row, err := EncodeRow(info.Columns, values)
	if err != nil {
		return err
	}
	db, err := e.catalog.Database(dbName)
	if err != nil {
		return err
	}
	key := KeyFor(db.ID, info.ID, values[0].Int)
	// column[0] is always the primary key; a repeated value must be
	// rejected, matching a real SQL PRIMARY KEY, not silently overwrite the
	// existing row (found by the randomized SQLite-comparison test).
	if _, found, err := e.store.Get(ctx, key); err != nil {
		return fmt.Errorf("storage get failed: %w", err)
	} else if found {
		return fmt.Errorf("duplicate primary key value %s for table %q", formatValue(values[0]), table)
	}
	if err := e.store.Insert(ctx, key, row[:]); err != nil {
		return fmt.Errorf("storage insert failed: %w", err)
	}

	triggers, err := e.catalog.TriggersFor(dbName, table)
	if err != nil {
		return err
	}
	for _, trig := range triggers {
		childValues := make([]Value, len(trig.ActionValues))
		for i, tv := range trig.ActionValues {
			if tv.IsNewRef {
				idx := -1
				for j, c := range info.Columns {
					if c.Name == tv.Column {
						idx = j
						break
					}
				}
				if idx == -1 {
					// Already validated at CREATE TRIGGER time; this would
					// only happen if the table's schema could change after
					// the trigger was created, which this subset doesn't
					// support (no ALTER TABLE) — defensive, not reachable
					// in practice today.
					return fmt.Errorf("trigger %q: NEW.%s no longer matches table %q's columns", trig.Name, tv.Column, table)
				}
				childValues[i] = values[idx]
			} else {
				childValues[i] = tv.Literal
			}
		}
		if err := e.insertRow(ctx, dbName, trig.ActionTable, childValues); err != nil {
			return fmt.Errorf("trigger %q (on %q) failed: %w — the original row above was still inserted; there is no transactional rollback between a row and its triggers yet", trig.Name, table, err)
		}
	}
	return nil
}

func (e *Engine) execSelect(ctx context.Context, s SelectStmt) (*QueryResult, error) {
	dbName, err := e.requireDB()
	if err != nil {
		return nil, err
	}
	info, err := e.catalog.Table(dbName, s.Table)
	if err != nil {
		return nil, err
	}
	db, err := e.catalog.Database(dbName)
	if err != nil {
		return nil, err
	}
	columnNames := make([]string, len(info.Columns))
	for i, c := range info.Columns {
		columnNames[i] = c.Name
	}

	// asOf is nil for the live, current state; non-nil (including *asOf==0,
	// "as of the empty database") means a historical replay. Using a pointer
	// here, not a 0-means-live uint64 sentinel, is the fix for a real bug a
	// test caught: AS OF VERSION 0 was indistinguishable from no AS OF
	// clause at all, so it silently returned live data instead of nothing.
	var asOf *uint64
	if s.AsOfVersion != nil {
		if *s.AsOfVersion < 0 {
			return nil, fmt.Errorf("AS OF VERSION must not be negative, got %d", *s.AsOfVersion)
		}
		v := uint64(*s.AsOfVersion)
		asOf = &v
	}

	if s.Where == nil {
		return e.fullScan(ctx, db.ID, s.Table, info, columnNames, nil, asOf)
	}

	if s.Where.Column == info.Columns[0].Name {
		return e.pointLookup(ctx, db.ID, info, columnNames, s.Where.Value, asOf)
	}

	return e.fullScan(ctx, db.ID, s.Table, info, columnNames, s.Where, asOf)
}

// pointLookup is the "planner uses the index" path: WHERE is on the primary
// key, so this is a single Get by the exact key, not a scan over the table.
// asOf is 0 for "the current, live value"; non-zero means a historical
// replay as of that version (see sql_store.go's GetAsOf doc comment).
func (e *Engine) pointLookup(ctx context.Context, dbID uint8, info *TableInfo, columnNames []string, pkValue Value, asOf *uint64) (*QueryResult, error) {
	if !pkValue.IsInt {
		return nil, fmt.Errorf("primary key column %q is INTEGER, WHERE value was a string", info.Columns[0].Name)
	}
	key := KeyFor(dbID, info.ID, pkValue.Int)
	var data []byte
	var found bool
	var err error
	if asOf == nil {
		data, found, err = e.store.Get(ctx, key)
	} else {
		data, found, err = e.store.GetAsOf(ctx, key, *asOf)
	}
	if err != nil {
		return nil, fmt.Errorf("storage get failed: %w", err)
	}
	step := fmt.Sprintf("point lookup by primary key %q (index: direct Get, no scan)", info.Columns[0].Name)
	if asOf != nil {
		step += fmt.Sprintf(" — as of version %d", *asOf)
	}
	trace := &ExplainTrace{
		Steps:        []string{step},
		RowsExamined: 1,
	}
	if !found {
		trace.RowsReturned = 0
		return &QueryResult{Columns: columnNames, Rows: [][]Value{}, Trace: trace}, nil
	}
	row, err := DecodeRow(info.Columns, data)
	if err != nil {
		return nil, err
	}
	trace.RowsReturned = 1
	return &QueryResult{Columns: columnNames, Rows: [][]Value{row}, Trace: trace}, nil
}

// fullScan is the fallback path: either no WHERE clause at all, or a WHERE
// on a non-primary-key column (which this engine has no index for — only
// the primary key is indexed, by construction of the keyspace itself). asOf
// is 0 for the live state, non-zero for a historical replay (see pointLookup).
func (e *Engine) fullScan(ctx context.Context, dbID uint8, table string, info *TableInfo, columnNames []string, where *WhereClause, asOf *uint64) (*QueryResult, error) {
	start, end := TableKeyRange(dbID, info.ID)
	var entries []Entry
	var err error
	if asOf == nil {
		entries, err = e.store.Range(ctx, start, end)
	} else {
		entries, err = e.store.RangeAsOf(ctx, start, end, *asOf)
	}
	if err != nil {
		return nil, fmt.Errorf("storage range scan failed: %w", err)
	}

	var whereColIndex = -1
	if where != nil {
		for i, c := range info.Columns {
			if c.Name == where.Column {
				whereColIndex = i
				break
			}
		}
		if whereColIndex == -1 {
			return nil, fmt.Errorf("no such column %q on table %q", where.Column, table)
		}
	}

	rows := make([][]Value, 0, len(entries))
	for _, entry := range entries {
		row, err := DecodeRow(info.Columns, entry.Value)
		if err != nil {
			return nil, err
		}
		if where == nil || valuesEqual(row[whereColIndex], where.Value) {
			rows = append(rows, row)
		}
	}

	scanStep := fmt.Sprintf("full table scan over all rows of %q (no usable index: scan matches every row)", table)
	if asOf != nil {
		scanStep += fmt.Sprintf(" — as of version %d", *asOf)
	}
	steps := []string{scanStep}
	if where != nil {
		steps = append(steps, fmt.Sprintf("filtered %d rows down to %d by predicate %s = %s", len(entries), len(rows), where.Column, formatValue(where.Value)))
	}

	return &QueryResult{
		Columns: columnNames,
		Rows:    rows,
		Trace: &ExplainTrace{
			Steps:        steps,
			RowsExamined: len(entries),
			RowsReturned: len(rows),
		},
	}, nil
}

func valuesEqual(a, b Value) bool {
	if a.IsInt != b.IsInt {
		return false
	}
	if a.IsInt {
		return a.Int == b.Int
	}
	return a.Str == b.Str
}

func formatValue(v Value) string {
	if v.IsInt {
		return fmt.Sprintf("%d", v.Int)
	}
	return fmt.Sprintf("%q", v.Str)
}
