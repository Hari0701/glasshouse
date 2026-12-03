package sql

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"testing"
)

// fakeStore is an in-memory Store for engine tests — the engine's own logic
// (planning, row encode/decode, the explain trace) is what's under test
// here; the real network/Rust round trip is already covered separately by
// server/client_test.go's end-to-end tests.
//
// It keeps a genuine append-only history (not just a map), so GetAsOf /
// RangeAsOf are real historical replays here too, not a stub that always
// agrees with Get/Range — the same honesty standard as the real storage
// engine's Database::as_of. Its transaction support mirrors
// storage/src/grpc_server.rs's own rules for real: only one open
// transaction at a time, buffered writes invisible to anyone else until
// Commit, Commit applies the whole buffer atomically (all-or-nothing within
// this fake's own process memory — there's no crash to protect against
// here, but the all-or-nothing *application order* is still real).
type fakeStore struct {
	data    map[uint64][]byte
	history []Entry // every insert, in order, including overwrites

	openTxnID uint64 // 0 = none open
	nextTxnID uint64
	buffered  []Entry // this transaction's own not-yet-committed writes
}

func newFakeStore() *fakeStore { return &fakeStore{data: map[uint64][]byte{}} }

func (f *fakeStore) Insert(_ context.Context, key uint64, value []byte) error {
	cp := make([]byte, len(value))
	copy(cp, value)
	f.data[key] = cp
	f.history = append(f.history, Entry{Key: key, Value: cp})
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

// replayAsOf rebuilds the key->value map as it stood after exactly `version`
// operations (history[:version]) — the same semantics as the real engine's
// Database::as_of.
func (f *fakeStore) replayAsOf(version uint64) map[uint64][]byte {
	snap := map[uint64][]byte{}
	n := version
	if n > uint64(len(f.history)) {
		n = uint64(len(f.history))
	}
	for _, e := range f.history[:n] {
		snap[e.Key] = e.Value
	}
	return snap
}

func (f *fakeStore) GetAsOf(_ context.Context, key, version uint64) ([]byte, bool, error) {
	v, ok := f.replayAsOf(version)[key]
	return v, ok, nil
}

func (f *fakeStore) RangeAsOf(_ context.Context, start, end, version uint64) ([]Entry, error) {
	var out []Entry
	for k, v := range f.replayAsOf(version) {
		if k >= start && k <= end {
			out = append(out, Entry{Key: k, Value: v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (f *fakeStore) CurrentVersion(_ context.Context) (uint64, error) {
	return uint64(len(f.history)), nil
}

func (f *fakeStore) BeginTxn(_ context.Context) (uint64, error) {
	if f.openTxnID != 0 {
		return 0, fmt.Errorf("a transaction is already in progress (id %d)", f.openTxnID)
	}
	f.nextTxnID++
	f.openTxnID = f.nextTxnID
	f.buffered = nil
	return f.openTxnID, nil
}

func (f *fakeStore) checkTxn(txnID uint64) error {
	if f.openTxnID == 0 || f.openTxnID != txnID {
		return fmt.Errorf("no open transaction with id %d", txnID)
	}
	return nil
}

func (f *fakeStore) InsertTxn(_ context.Context, txnID, key uint64, value []byte) error {
	if err := f.checkTxn(txnID); err != nil {
		return err
	}
	cp := make([]byte, len(value))
	copy(cp, value)
	f.buffered = append(f.buffered, Entry{Key: key, Value: cp})
	return nil
}

func (f *fakeStore) GetTxn(_ context.Context, txnID, key uint64) ([]byte, bool, error) {
	if err := f.checkTxn(txnID); err != nil {
		return nil, false, err
	}
	for i := len(f.buffered) - 1; i >= 0; i-- {
		if f.buffered[i].Key == key {
			return f.buffered[i].Value, true, nil
		}
	}
	v, ok := f.data[key]
	return v, ok, nil
}

func (f *fakeStore) RangeTxn(_ context.Context, txnID, start, end uint64) ([]Entry, error) {
	if err := f.checkTxn(txnID); err != nil {
		return nil, err
	}
	merged := map[uint64][]byte{}
	for k, v := range f.data {
		if k >= start && k <= end {
			merged[k] = v
		}
	}
	for _, e := range f.buffered {
		if e.Key >= start && e.Key <= end {
			merged[e.Key] = e.Value
		}
	}
	var out []Entry
	for k, v := range merged {
		out = append(out, Entry{Key: k, Value: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (f *fakeStore) CommitTxn(_ context.Context, txnID uint64) error {
	if err := f.checkTxn(txnID); err != nil {
		return err
	}
	for _, e := range f.buffered {
		f.data[e.Key] = e.Value
		f.history = append(f.history, e)
	}
	f.openTxnID = 0
	f.buffered = nil
	return nil
}

func (f *fakeStore) RollbackTxn(_ context.Context, txnID uint64) error {
	if err := f.checkTxn(txnID); err != nil {
		return err
	}
	f.openTxnID = 0
	f.buffered = nil
	return nil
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

func TestShowVersionReportsOperationCount(t *testing.T) {
	e := newTestEngine(t)
	res := mustExec(t, e, "SHOW VERSION")
	if res.Message != "current version: 0" {
		t.Fatalf("expected version 0 on an empty database, got %q", res.Message)
	}
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO users VALUES (1, 'alice')")
	mustExec(t, e, "INSERT INTO users VALUES (2, 'bob')")
	res = mustExec(t, e, "SHOW VERSION")
	if res.Message != "current version: 2" {
		t.Fatalf("expected version 2 after 2 inserts, got %q", res.Message)
	}
}

func TestSelectAsOfVersionReflectsHistoricalState(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO users VALUES (1, 'alice')")
	mustExec(t, e, "INSERT INTO users VALUES (2, 'bob')")

	// As of version 1, only alice existed.
	res := mustExec(t, e, "SELECT * FROM users AS OF VERSION 1")
	if len(res.Rows) != 1 || res.Rows[0][1].Str != "alice" {
		t.Fatalf("expected only alice as of version 1, got %+v", res.Rows)
	}
	if !containsAll(res.Trace.Steps[0], "as of version 1") {
		t.Fatalf("expected the trace to mention the AS OF version, got %+v", res.Trace.Steps)
	}

	// As of version 0 (empty), nobody existed yet.
	res = mustExec(t, e, "SELECT * FROM users AS OF VERSION 0")
	if len(res.Rows) != 0 {
		t.Fatalf("expected no rows as of version 0, got %+v", res.Rows)
	}

	// The live table has both rows.
	res = mustExec(t, e, "SELECT * FROM users")
	if len(res.Rows) != 2 {
		t.Fatalf("expected 2 live rows, got %d", len(res.Rows))
	}
}

func TestSelectAsOfVersionWithPrimaryKeyLookup(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE users (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO users VALUES (1, 'alice')")
	mustExec(t, e, "INSERT INTO users VALUES (2, 'bob')")

	res := mustExec(t, e, "SELECT * FROM users AS OF VERSION 1 WHERE id = 2")
	if len(res.Rows) != 0 {
		t.Fatalf("bob did not exist yet as of version 1, expected no rows, got %+v", res.Rows)
	}

	res = mustExec(t, e, "SELECT * FROM users AS OF VERSION 2 WHERE id = 2")
	if len(res.Rows) != 1 || res.Rows[0][1].Str != "bob" {
		t.Fatalf("expected bob as of version 2, got %+v", res.Rows)
	}
}

func TestTransactionCommitAppliesAllWrites(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE accounts (id INTEGER, name TEXT)")

	mustExec(t, e, "BEGIN")
	mustExec(t, e, "INSERT INTO accounts VALUES (1, 'alice')")
	mustExec(t, e, "INSERT INTO accounts VALUES (2, 'bob')")
	mustExec(t, e, "COMMIT")

	res := mustExec(t, e, "SELECT * FROM accounts")
	if len(res.Rows) != 2 {
		t.Fatalf("expected both rows visible after commit, got %d", len(res.Rows))
	}
}

func TestTransactionRollbackAppliesNothing(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE accounts (id INTEGER, name TEXT)")
	mustExec(t, e, "INSERT INTO accounts VALUES (1, 'alice')") // committed before the transaction

	mustExec(t, e, "BEGIN")
	mustExec(t, e, "INSERT INTO accounts VALUES (2, 'bob')")
	mustExec(t, e, "ROLLBACK")

	res := mustExec(t, e, "SELECT * FROM accounts")
	if len(res.Rows) != 1 || res.Rows[0][1].Str != "alice" {
		t.Fatalf("expected only the pre-transaction row to survive rollback, got %+v", res.Rows)
	}
}

func TestTransactionSeesItsOwnUncommittedInsertButNoAutocommitReaderDoes(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE accounts (id INTEGER, name TEXT)")

	mustExec(t, e, "BEGIN")
	mustExec(t, e, "INSERT INTO accounts VALUES (1, 'alice')")
	// The duplicate-primary-key check reads before inserting (insertRow), so
	// this also proves read-your-own-writes is wired correctly: a second
	// insert of the same key inside the SAME open transaction must be
	// rejected, exactly like it would be outside a transaction.
	_, err := e.Execute(context.Background(), "INSERT INTO accounts VALUES (1, 'dup')")
	if err == nil {
		t.Fatal("expected a duplicate primary key error even for a key only inserted earlier in this same open transaction")
	}

	res := mustExec(t, e, "SELECT * FROM accounts WHERE id = 1")
	if len(res.Rows) != 1 || res.Rows[0][1].Str != "alice" {
		t.Fatalf("expected the transaction's own read to see its own uncommitted insert, got %+v", res.Rows)
	}

	mustExec(t, e, "ROLLBACK")
}

func TestBeginTwiceWithoutCommitFails(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "BEGIN")
	_, err := e.Execute(context.Background(), "BEGIN")
	if err == nil {
		t.Fatal("expected starting a second transaction while one is open to fail")
	}
	mustExec(t, e, "ROLLBACK")
}

func TestCommitWithoutBeginFails(t *testing.T) {
	e := newTestEngine(t)
	_, err := e.Execute(context.Background(), "COMMIT")
	if err == nil {
		t.Fatal("expected COMMIT with no open transaction to fail")
	}
}

func TestRollbackWithoutBeginFails(t *testing.T) {
	e := newTestEngine(t)
	_, err := e.Execute(context.Background(), "ROLLBACK")
	if err == nil {
		t.Fatal("expected ROLLBACK with no open transaction to fail")
	}
}

func TestAsOfVersionRejectedInsideOpenTransaction(t *testing.T) {
	e := newTestEngine(t)
	mustExec(t, e, "CREATE TABLE accounts (id INTEGER, name TEXT)")
	mustExec(t, e, "BEGIN")
	_, err := e.Execute(context.Background(), "SELECT * FROM accounts AS OF VERSION 0")
	if err == nil {
		t.Fatal("expected AS OF VERSION to be rejected inside an open transaction")
	}
	mustExec(t, e, "ROLLBACK")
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
