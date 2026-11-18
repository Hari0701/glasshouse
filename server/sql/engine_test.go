package sql

import (
	"context"
	"path/filepath"
	"sort"
	"testing"
)

// fakeStore is an in-memory Store for engine tests — the engine's own logic
// (planning, row encode/decode, the explain trace) is what's under test
// here; the real network/Rust round trip is already covered separately by
// server/client_test.go's end-to-end tests.
type fakeStore struct {
	data map[uint64][]byte
}

func newFakeStore() *fakeStore { return &fakeStore{data: map[uint64][]byte{}} }

func (f *fakeStore) Insert(_ context.Context, key uint64, value []byte) error {
	cp := make([]byte, len(value))
	copy(cp, value)
	f.data[key] = cp
	return nil
}

func (f *fakeStore) Get(_ context.Context, key uint64) ([]byte, bool, error) {
	v, ok := f.data[key]
	return v, ok, nil
}

func (f *fakeStore) Range(_ context.Context, start, end uint64) ([]Entry, error) {
	var out []Entry
	for k, v := range f.data {
		if k >= start && k <= end {
			out = append(out, Entry{Key: k, Value: v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// newTestEngine returns an engine with a database already created and
// selected (USE'd) — most tests care about table/row behavior, not the
// database layer itself, so they shouldn't all have to spell out
// CREATE DATABASE/USE. Tests that specifically exercise multi-database
// behavior build their own engine instead (see TestMultipleDatabasesAreIsolated).
func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	cat, err := OpenCatalog(filepath.Join(t.TempDir(), "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(cat, newFakeStore())
	mustExec(t, e, "CREATE DATABASE testdb")
	mustExec(t, e, "USE testdb")
	return e
}

func mustExec(t *testing.T, e *Engine, src string) *QueryResult {
	t.Helper()
	res, err := e.Execute(context.Background(), src)
	if err != nil {
		t.Fatalf("exec %q: %v", src, err)
	}
	return res
}

func TestCreateInsertSelectEndToEnd(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO users VALUES (1, 'alice')")
	mustExec(t, e, "INSERT INTO users VALUES (2, 'bob')")

	res := mustExec(t, e, "SELECT * FROM users")
	if len(res.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(res.Rows))
	}
	if res.Trace == nil || res.Trace.RowsReturned != 2 {
		t.Fatalf("expected a trace with RowsReturned=2, got %+v", res.Trace)
	}
}

func TestSelectByPrimaryKeyUsesPointLookupTrace(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO users VALUES (7, 'carol')")

	res := mustExec(t, e, "SELECT * FROM users WHERE id = 7")
	if len(res.Rows) != 1 || res.Rows[0][1].Str != "carol" {
		t.Fatalf("expected one row for carol, got %+v", res.Rows)
	}
	if res.Trace.RowsExamined != 1 {
		t.Fatalf("a primary-key lookup must examine exactly 1 row (a direct Get), got %d", res.Trace.RowsExamined)
	}
	foundIndexMention := false
	for _, step := range res.Trace.Steps {
		if containsAll(step, "point lookup", "primary key") {
			foundIndexMention = true
		}
	}
	if !foundIndexMention {
		t.Fatalf("expected the trace to mention a point lookup by primary key, got %+v", res.Trace.Steps)
	}
}

func TestSelectByPrimaryKeyMissingReturnsNoRows(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	res := mustExec(t, e, "SELECT * FROM users WHERE id = 999")
	if len(res.Rows) != 0 {
		t.Fatalf("expected 0 rows for a missing key, got %d", len(res.Rows))
	}
}

func TestSelectByNonKeyColumnUsesFullScanAndFiltersCorrectly(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO users VALUES (1, 'alice')")
	mustExec(t, e, "INSERT INTO users VALUES (2, 'bob')")
	mustExec(t, e, "INSERT INTO users VALUES (3, 'alice')")

	res := mustExec(t, e, "SELECT * FROM users WHERE name = 'alice'")
	if len(res.Rows) != 2 {
		t.Fatalf("expected 2 rows matching name='alice', got %d", len(res.Rows))
	}
	if res.Trace.RowsExamined != 3 {
		t.Fatalf("a non-key filter must examine every row (3), got %d", res.Trace.RowsExamined)
	}
	if res.Trace.RowsReturned != 2 {
		t.Fatalf("expected RowsReturned=2, got %d", res.Trace.RowsReturned)
	}
	foundScanMention := false
	for _, step := range res.Trace.Steps {
		if containsAll(step, "full table scan") {
			foundScanMention = true
		}
	}
	if !foundScanMention {
		t.Fatalf("expected the trace to mention a full table scan, got %+v", res.Trace.Steps)
	}
}

func TestTwoTablesDoNotInterfere(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE a (id INTEGER, v TEXT)")
	mustExec(t, e, "CREATE TABLE b (id INTEGER, v TEXT)")
	mustExec(t, e, "INSERT INTO a VALUES (1, 'from-a')")
	mustExec(t, e, "INSERT INTO b VALUES (1, 'from-b')")

	ra := mustExec(t, e, "SELECT * FROM a")
	rb := mustExec(t, e, "SELECT * FROM b")
	if len(ra.Rows) != 1 || ra.Rows[0][1].Str != "from-a" {
		t.Fatalf("table a's row leaked or missing: %+v", ra.Rows)
	}
	if len(rb.Rows) != 1 || rb.Rows[0][1].Str != "from-b" {
		t.Fatalf("table b's row leaked or missing: %+v", rb.Rows)
	}
}

func TestInsertIntoNonexistentTableFails(t *testing.T) {
	e := newTestEngine(t)
	_, err := e.Execute(context.Background(), "INSERT INTO ghost VALUES (1, 'x')")
	if err == nil {
		t.Fatal("expected an error inserting into a table that was never created")
	}
}

func TestInsertFailsWithoutUse(t *testing.T) {
	cat, err := OpenCatalog(filepath.Join(t.TempDir(), "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(cat, newFakeStore())
	_, err = e.Execute(context.Background(), "CREATE TABLE users (id INTEGER, name TEXT)")
	if err == nil {
		t.Fatal("expected an error creating a table before any USE <database>")
	}
}

func TestMultipleDatabasesAreIsolated(t *testing.T) {
	cat, err := OpenCatalog(filepath.Join(t.TempDir(), "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(cat, newFakeStore())

	mustExec(t, e, "CREATE DATABASE shop")
	mustExec(t, e, "CREATE DATABASE blog")

	mustExec(t, e, "USE shop")
	mustExec(t, e, "CREATE TABLE items (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO items VALUES (1, 'widget')")

	mustExec(t, e, "USE blog")
	mustExec(t, e, "CREATE TABLE items (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO items VALUES (1, 'first post')")

	blogRes := mustExec(t, e, "SELECT * FROM items")
	if len(blogRes.Rows) != 1 || blogRes.Rows[0][1].Str != "first post" {
		t.Fatalf("blog.items should only have its own row, got %+v", blogRes.Rows)
	}

	mustExec(t, e, "USE shop")
	shopRes := mustExec(t, e, "SELECT * FROM items")
	if len(shopRes.Rows) != 1 || shopRes.Rows[0][1].Str != "widget" {
		t.Fatalf("shop.items should only have its own row, got %+v", shopRes.Rows)
	}
}

func TestTriggerFiresOnInsert(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE accounts (id INTEGER, name TEXT)")
	mustExec(t, e, "CREATE TABLE audit_log (id INTEGER, name TEXT)")
	mustExec(t, e, "CREATE TRIGGER log_insert AFTER INSERT ON accounts INSERT INTO audit_log VALUES (NEW.id, NEW.name)")

	mustExec(t, e, "INSERT INTO accounts VALUES (1, 'alice')")

	logRes := mustExec(t, e, "SELECT * FROM audit_log")
	if len(logRes.Rows) != 1 || logRes.Rows[0][0].Int != 1 || logRes.Rows[0][1].Str != "alice" {
		t.Fatalf("expected the trigger to have copied the row into audit_log, got %+v", logRes.Rows)
	}

	// The original insert must still have happened too — a trigger is an
	// addition, not a redirect.
	acctRes := mustExec(t, e, "SELECT * FROM accounts WHERE id = 1")
	if len(acctRes.Rows) != 1 || acctRes.Rows[0][1].Str != "alice" {
		t.Fatalf("expected the original row to still be inserted into accounts, got %+v", acctRes.Rows)
	}
}

func TestTriggerRejectsUnknownNewColumn(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE accounts (id INTEGER, name TEXT)")
	mustExec(t, e, "CREATE TABLE audit_log (id INTEGER, note TEXT)")
	_, err := e.Execute(context.Background(), "CREATE TRIGGER bad AFTER INSERT ON accounts INSERT INTO audit_log VALUES (NEW.id, NEW.nope)")
	if err == nil {
		t.Fatal("expected an error referencing NEW.nope, a column accounts does not have")
	}
}

func TestSelectUnknownColumnFails(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	_, err := e.Execute(context.Background(), "SELECT * FROM users WHERE nope = 1")
	if err == nil {
		t.Fatal("expected an error filtering on a column that doesn't exist")
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !contains(s, sub) {
			return false
		}
	}
	return true
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
