package sql

import (
	"context"
	"fmt"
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
// only populated for SELECT; Trace is only populated for SELECT (CREATE
// TABLE and INSERT have nothing to explain — they don't choose between a
// scan and an index lookup).
type QueryResult struct {
	Message string
	Columns []string
	Rows    [][]Value
	Trace   *ExplainTrace
}

type Engine struct {
	catalog *Catalog
	store   Store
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
	case CreateTableStmt:
		return e.execCreateTable(s)
	case InsertStmt:
		return e.execInsert(ctx, s)
	case SelectStmt:
		return e.execSelect(ctx, s)
	default:
		return nil, fmt.Errorf("internal error: unhandled statement type %T", stmt)
	}
}

func (e *Engine) execCreateTable(s CreateTableStmt) (*QueryResult, error) {
	if _, err := e.catalog.CreateTable(s.Table, s.Columns); err != nil {
		return nil, err
	}
	return &QueryResult{Message: fmt.Sprintf("table %q created", s.Table)}, nil
}

func (e *Engine) execInsert(ctx context.Context, s InsertStmt) (*QueryResult, error) {
	info, err := e.catalog.Table(s.Table)
	if err != nil {
		return nil, err
	}
	if len(s.Values) != len(info.Columns) {
		return nil, fmt.Errorf("table %q has %d columns, but INSERT supplied %d values", s.Table, len(info.Columns), len(s.Values))
	}
	// The parser already guarantees column[0] (the primary key) is INTEGER;
	// the first value must match that at insert time too.
	if !s.Values[0].IsInt {
		return nil, fmt.Errorf("primary key column %q is INTEGER, got a string value", info.Columns[0].Name)
	}
	row, err := EncodeRow(info.Columns, s.Values)
	if err != nil {
		return nil, err
	}
	key := KeyFor(info.ID, s.Values[0].Int)
	// column[0] is always the primary key (v0.3 rule); a repeated value must
	// be rejected, matching a real SQL PRIMARY KEY, not silently overwrite
	// the existing row. Found by the randomized SQLite-comparison test,
	// which inserted a repeated id and saw glasshouse keep one row where
	// SQLite kept two (SQLite without a PK) — the fix is this check, not
	// loosening the comparison, since real SQL INSERT on a PK conflict
	// errors rather than upserting.
	if _, found, err := e.store.Get(ctx, key); err != nil {
		return nil, fmt.Errorf("storage get failed: %w", err)
	} else if found {
		return nil, fmt.Errorf("duplicate primary key value %s for table %q", formatValue(s.Values[0]), s.Table)
	}
	if err := e.store.Insert(ctx, key, row[:]); err != nil {
		return nil, fmt.Errorf("storage insert failed: %w", err)
	}
	return &QueryResult{Message: "1 row inserted"}, nil
}

func (e *Engine) execSelect(ctx context.Context, s SelectStmt) (*QueryResult, error) {
	info, err := e.catalog.Table(s.Table)
	if err != nil {
		return nil, err
	}
	columnNames := make([]string, len(info.Columns))
	for i, c := range info.Columns {
		columnNames[i] = c.Name
	}

	if s.Where == nil {
		return e.fullScan(ctx, s.Table, info, columnNames, nil)
	}

	if s.Where.Column == info.Columns[0].Name {
		return e.pointLookup(ctx, info, columnNames, s.Where.Value)
	}

	return e.fullScan(ctx, s.Table, info, columnNames, s.Where)
}

// pointLookup is the "planner uses the index" path: WHERE is on the primary
// key, so this is a single Get by the exact key, not a scan over the table.
func (e *Engine) pointLookup(ctx context.Context, info *TableInfo, columnNames []string, pkValue Value) (*QueryResult, error) {
	if !pkValue.IsInt {
		return nil, fmt.Errorf("primary key column %q is INTEGER, WHERE value was a string", info.Columns[0].Name)
	}
	key := KeyFor(info.ID, pkValue.Int)
	data, found, err := e.store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("storage get failed: %w", err)
	}
	trace := &ExplainTrace{
		Steps:        []string{fmt.Sprintf("point lookup by primary key %q (index: direct Get, no scan)", info.Columns[0].Name)},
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
// on a non-primary-key column (which this engine has no index for — v0.3
// only indexes the primary key, by construction of the keyspace itself).
func (e *Engine) fullScan(ctx context.Context, table string, info *TableInfo, columnNames []string, where *WhereClause) (*QueryResult, error) {
	start, end := TableKeyRange(info.ID)
	entries, err := e.store.Range(ctx, start, end)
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

	steps := []string{fmt.Sprintf("full table scan over all rows of %q (no usable index: scan matches every row)", table)}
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
