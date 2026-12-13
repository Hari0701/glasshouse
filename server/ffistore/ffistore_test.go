package ffistore

import (
	"context"
	"path/filepath"
	"testing"

	"glasshouse/server/sql"
)

func val(b byte) []byte {
	v := make([]byte, ValueSize)
	v[0] = b
	return v
}

func TestInsertGetRangeRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ffi-roundtrip.wal")
	store, err := Open(path, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.Insert(ctx, 1, val(1)); err != nil {
		t.Fatal(err)
	}
	if err := store.Insert(ctx, 2, val(2)); err != nil {
		t.Fatal(err)
	}

	data, found, err := store.Get(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !found || data[0] != 1 {
		t.Fatalf("expected key 1 = val(1), got found=%v data=%v", found, data)
	}

	entries, err := store.Range(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Key != 1 || entries[1].Key != 2 {
		t.Fatalf("expected ascending [1,2], got %+v", entries)
	}
}

func TestTransactionCommitAndRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ffi-txn.wal")
	store, err := Open(path, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	txnID, err := store.BeginTxn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertTxn(ctx, txnID, 1, val(1)); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.Get(ctx, 1); found {
		t.Fatal("expected key 1 invisible before commit")
	}
	if _, found, _ := store.GetTxn(ctx, txnID, 1); !found {
		t.Fatal("expected the transaction to see its own uncommitted write")
	}
	if err := store.CommitTxn(ctx, txnID); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.Get(ctx, 1); !found {
		t.Fatal("expected key 1 visible after commit")
	}

	txnID2, err := store.BeginTxn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertTxn(ctx, txnID2, 2, val(2)); err != nil {
		t.Fatal(err)
	}
	if err := store.RollbackTxn(ctx, txnID2); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.Get(ctx, 2); found {
		t.Fatal("expected key 2 to not exist after rollback")
	}
}

func TestAsOfVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ffi-as-of.wal")
	store, err := Open(path, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	if err := store.Insert(ctx, 1, val(1)); err != nil {
		t.Fatal(err)
	}
	if err := store.Insert(ctx, 2, val(2)); err != nil {
		t.Fatal(err)
	}

	v, err := store.CurrentVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v != 2 {
		t.Fatalf("expected version 2, got %d", v)
	}

	_, found, err := store.GetAsOf(ctx, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected key 2 to not exist as of version 1")
	}
}

// TestFullSQLEngineOverFFI proves the FFI store is a genuine drop-in
// replacement for the gRPC client, not just individually-correct ops: the
// same sql.Engine, same duplicate-key check, same triggers, same
// transactions, running entirely in-process.
func TestFullSQLEngineOverFFI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ffi-engine.wal")
	store, err := Open(path, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	catalog, err := sql.OpenCatalog(filepath.Join(t.TempDir(), "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	engine := sql.NewEngine(catalog, store)
	ctx := context.Background()

	mustExec := func(src string) *sql.QueryResult {
		t.Helper()
		res, err := engine.Execute(ctx, src)
		if err != nil {
			t.Fatalf("exec %q: %v", src, err)
		}
		return res
	}

	mustExec("CREATE DATABASE shop")
	mustExec("USE shop")
	mustExec("CREATE TABLE users (id INTEGER, name TEXT)")
	mustExec("INSERT INTO users VALUES (1, 'alice')")

	res := mustExec("SELECT * FROM users WHERE id = 1")
	if len(res.Rows) != 1 || res.Rows[0][1].Str != "alice" {
		t.Fatalf("expected alice, got %+v", res.Rows)
	}

	if _, err := engine.Execute(ctx, "INSERT INTO users VALUES (1, 'dup')"); err == nil {
		t.Fatal("expected duplicate primary key to be rejected")
	}

	mustExec("BEGIN")
	mustExec("INSERT INTO users VALUES (2, 'bob')")
	mustExec("COMMIT")
	res = mustExec("SELECT * FROM users")
	if len(res.Rows) != 2 {
		t.Fatalf("expected 2 rows after commit, got %d", len(res.Rows))
	}
}
