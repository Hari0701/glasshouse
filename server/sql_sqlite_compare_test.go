package server

// v0.3 exit criterion: a randomized comparison test that runs the same
// sequence of CREATE TABLE / INSERT / SELECT statements against (a) the real
// glasshouse engine — sql.Engine talking to the real Rust storage server
// over real gRPC, the same path client_test.go exercises — and (b) a real
// SQLite (modernc.org/sqlite, pure Go, no cgo), and asserts every SELECT
// returns the same rows from both. SQLite is the reference here only because
// it's a mature, trusted SQL engine to diff against — glasshouse doesn't
// depend on it or wrap it.

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"path/filepath"
	"sort"
	"testing"

	glasshousesql "glasshouse/server/sql"

	_ "modernc.org/sqlite"
)

// row is a comparable snapshot of one result row, used so two [][]Value
// results (one from glasshouse, one scanned out of database/sql) can be
// diffed without caring about column-type plumbing differences between the
// two engines.
type row struct {
	id   int64
	name string
}

func rowsFromGlasshouse(res *glasshousesql.QueryResult) []row {
	out := make([]row, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, row{id: r[0].Int, name: r[1].Str})
	}
	return out
}

func sortRows(rs []row) {
	sort.Slice(rs, func(i, j int) bool { return rs[i].id < rs[j].id })
}

func TestRandomizedComparisonAgainstSQLite(t *testing.T) {
	// --- glasshouse side: real Rust storage server + real gRPC client, same
	// setup as TestInsertGetRangeAgainstRealRustServer. ---
	bin := buildRustServer(t)
	port := freePort(t)
	tmpDir := t.TempDir()
	walPath := filepath.Join(tmpDir, "compare.wal")

	_, cleanup := startServer(t, bin, walPath, port)
	defer cleanup()

	client, err := Dial(fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	catalog, err := glasshousesql.OpenCatalog(filepath.Join(tmpDir, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	engine := glasshousesql.NewEngine(catalog, client)
	ctx := context.Background()

	// --- reference side: real SQLite, in-memory. ---
	ref, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Close()

	if _, err := engine.Execute(ctx, "CREATE DATABASE compare"); err != nil {
		t.Fatalf("glasshouse CREATE DATABASE: %v", err)
	}
	if _, err := engine.Execute(ctx, "USE compare"); err != nil {
		t.Fatalf("glasshouse USE: %v", err)
	}
	// glasshouse's column[0] is always the primary key by convention (not
	// expressed in its own CREATE TABLE syntax, which has no PRIMARY KEY
	// clause yet); the SQLite reference needs id declared PRIMARY KEY
	// explicitly so a duplicate insert errors on both sides the same way.
	if _, err := engine.Execute(ctx, "CREATE TABLE accounts (id INTEGER, name TEXT)"); err != nil {
		t.Fatalf("glasshouse CREATE TABLE: %v", err)
	}
	if _, err := ref.ExecContext(ctx, "CREATE TABLE accounts (id INTEGER PRIMARY KEY, name TEXT)"); err != nil {
		t.Fatalf("sqlite CREATE TABLE: %v", err)
	}

	rnd := rand.New(rand.NewSource(1))
	const alphabet = "abcdefghijklmnopqrstuvwxyz"
	randomName := func() string {
		n := 3 + rnd.Intn(8)
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rnd.Intn(len(alphabet))]
		}
		return string(b)
	}

	var insertedIDs []int64
	const numOps = 500

	for i := 0; i < numOps; i++ {
		// Keep ids in a fairly small range so point lookups and WHERE-filter
		// scans both regularly hit existing rows, not just misses.
		switch {
		case i < 20 || rnd.Intn(3) == 0:
			// Insert (always do the first 20 so there's real data to query
			// right away, then keep inserting ~1/3 of the time after that).
			id := int64(rnd.Intn(100))
			name := randomName()
			insertSQL := fmt.Sprintf("INSERT INTO accounts VALUES (%d, '%s')", id, name)

			_, gErr := engine.Execute(ctx, insertSQL)
			_, rErr := ref.ExecContext(ctx, insertSQL)
			if (gErr == nil) != (rErr == nil) {
				t.Fatalf("op %d: insert id=%d divergent error: glasshouse=%v sqlite=%v", i, id, gErr, rErr)
			}
			if gErr == nil {
				insertedIDs = append(insertedIDs, id)
			}

		case rnd.Intn(2) == 0:
			// Point lookup by primary key: an id we've definitely inserted,
			// half the time, and a random (possibly-absent) one otherwise.
			var id int64
			if len(insertedIDs) > 0 && rnd.Intn(2) == 0 {
				id = insertedIDs[rnd.Intn(len(insertedIDs))]
			} else {
				id = int64(rnd.Intn(100))
			}
			selectSQL := fmt.Sprintf("SELECT * FROM accounts WHERE id = %d", id)
			compareSelect(t, ctx, engine, ref, selectSQL, i)

		default:
			// Full scan, either unfiltered or filtered on the non-key column.
			var selectSQL string
			if rnd.Intn(2) == 0 {
				selectSQL = "SELECT * FROM accounts"
			} else {
				selectSQL = fmt.Sprintf("SELECT * FROM accounts WHERE name = '%s'", randomName())
			}
			compareSelect(t, ctx, engine, ref, selectSQL, i)
		}
	}

	t.Logf("randomized comparison: %d ops, %d rows inserted, all SELECTs agreed with SQLite", numOps, len(insertedIDs))
}

func compareSelect(t *testing.T, ctx context.Context, engine *glasshousesql.Engine, ref *sql.DB, selectSQL string, op int) {
	t.Helper()

	gRes, gErr := engine.Execute(ctx, selectSQL)
	if gErr != nil {
		t.Fatalf("op %d: glasshouse %q: %v", op, selectSQL, gErr)
	}
	if gRes.Trace == nil {
		t.Fatalf("op %d: glasshouse %q: SELECT result carries no explain trace", op, selectSQL)
	}

	rRows, rErr := ref.QueryContext(ctx, selectSQL)
	if rErr != nil {
		t.Fatalf("op %d: sqlite %q: %v", op, selectSQL, rErr)
	}
	defer rRows.Close()

	var refRows []row
	for rRows.Next() {
		var r row
		if err := rRows.Scan(&r.id, &r.name); err != nil {
			t.Fatalf("op %d: scanning sqlite row: %v", op, err)
		}
		refRows = append(refRows, r)
	}
	if err := rRows.Err(); err != nil {
		t.Fatalf("op %d: sqlite row iteration: %v", op, err)
	}

	gotRows := rowsFromGlasshouse(gRes)
	sortRows(gotRows)
	sortRows(refRows)

	if len(gotRows) != len(refRows) {
		t.Fatalf("op %d: %q: row count mismatch: glasshouse=%d sqlite=%d\nglasshouse rows=%v\nsqlite rows=%v\ntrace=%v",
			op, selectSQL, len(gotRows), len(refRows), gotRows, refRows, gRes.Trace.Steps)
	}
	for i := range gotRows {
		if gotRows[i] != refRows[i] {
			t.Fatalf("op %d: %q: row mismatch at index %d: glasshouse=%v sqlite=%v", op, selectSQL, i, gotRows[i], refRows[i])
		}
	}
}
