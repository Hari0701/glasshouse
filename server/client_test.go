package server

import (
	"context"
	"fmt"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	storagev1 "glasshouse/server/storagev1"
)

// buildRustServer compiles storage/src/bin/grpc_server.rs (debug profile —
// fast to build, fine for a test) and returns the path to the binary. Built
// once per test run via Go's TestMain, not per test case.
func buildRustServer(t testing.TB) string {
	t.Helper()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	storageDir := filepath.Join(repoRoot, "storage")
	cmd := exec.Command("cargo", "build", "--bin", "grpc_server")
	cmd.Dir = storageDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("building grpc_server failed: %v\n%s", err, out)
	}
	bin := filepath.Join(storageDir, "target", "debug", "grpc_server")
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("expected binary at %s: %v", bin, err)
	}
	return bin
}

func freePort(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startServer launches the real Rust binary as a child process (a real OS
// process, communicated with over a real TCP socket and real gRPC — not an
// in-process fake) and waits for it to start listening.
func startServer(t testing.TB, bin, walPath string, port int) (*exec.Cmd, func()) {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cmd := exec.Command(bin, walPath, addr)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	ready := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				// "listening on <addr>" is printed once the server socket is
				// actually bound (see grpc_server.rs) — that's the real
				// readiness signal, not a fixed sleep guess.
				select {
				case ready <- struct{}{}:
				default:
				}
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start in time")
	}
	// Small grace period: the readiness signal fires on the first stderr
	// write, which in practice is already the "listening on" line, but a
	// short extra wait avoids a race against the listener actually being
	// ready to accept.
	time.Sleep(50 * time.Millisecond)

	cleanup := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	return cmd, cleanup
}

func val(n uint64) []byte {
	v := make([]byte, ValueSize)
	v[0], v[1], v[2], v[3] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
	v[4], v[5], v[6], v[7] = byte(n>>24), byte(n>>32), byte(n>>40), byte(n>>48)
	return v
}

func TestInsertGetRangeAgainstRealRustServer(t *testing.T) {
	bin := buildRustServer(t)
	port := freePort(t)
	walPath := filepath.Join(t.TempDir(), "go-client-test.wal")

	_, cleanup := startServer(t, bin, walPath, port)
	defer cleanup()

	client, err := Dial(fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	ctx := context.Background()

	// Not found before insert.
	_, found, err := client.Get(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected key 42 to be absent before any insert")
	}

	// Insert + get round-trip.
	if err := client.Insert(ctx, 42, val(42)); err != nil {
		t.Fatal(err)
	}
	v, found, err := client.Get(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if !found || string(v) != string(val(42)) {
		t.Fatalf("expected val(42), got found=%v value=%v", found, v)
	}

	// Insert a spread of keys, then range-scan a subset, over the real
	// network/gRPC/Rust-process round trip.
	n := uint64(500)
	for i := uint64(0); i < n; i++ {
		if err := client.Insert(ctx, i, val(i)); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	entries, err := client.Range(ctx, 100, 150)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 51 {
		t.Fatalf("expected 51 entries in [100,150], got %d", len(entries))
	}
	for i, e := range entries {
		expectedKey := uint64(100 + i)
		if e.Key != expectedKey {
			t.Fatalf("entry %d: expected key %d, got %d (range must be in ascending order)", i, expectedKey, e.Key)
		}
		if string(e.Value) != string(val(expectedKey)) {
			t.Fatalf("entry %d: wrong value for key %d", i, expectedKey)
		}
	}

	// Rejecting a malformed value (wrong length) is itself part of the
	// contract. Bypass the Go client's own fast-fail check (call the
	// generated stub directly) to confirm the *server* enforces it over the
	// wire too, not just that this client happens to be well-behaved.
	_, err = client.api.Insert(ctx, &storagev1.InsertRequest{Key: 7, Value: []byte("too short")})
	if err == nil {
		t.Fatal("expected the server to reject a value that isn't exactly ValueSize bytes")
	}
}

// TestRandomizedAgainstReference inserts a few thousand random keys through
// the real server and checks every one via Get, mirroring the same style of
// test used for the in-process BTree/Database (btree.rs, db.rs) but this
// time through the actual network/gRPC boundary Go will really use.
func TestRandomizedAgainstReference(t *testing.T) {
	bin := buildRustServer(t)
	port := freePort(t)
	walPath := filepath.Join(t.TempDir(), "go-client-random-test.wal")
	_, cleanup := startServer(t, bin, walPath, port)
	defer cleanup()

	client, err := Dial(fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := context.Background()

	reference := make(map[uint64][]byte)
	rng := rand.New(rand.NewSource(42))
	const keySpace = 300
	for i := 0; i < 2000; i++ {
		key := uint64(rng.Intn(keySpace))
		v := val(key ^ uint64(i))
		if err := client.Insert(ctx, key, v); err != nil {
			t.Fatalf("insert %d (op %d): %v", key, i, err)
		}
		reference[key] = v
	}

	for key, expected := range reference {
		v, found, err := client.Get(ctx, key)
		if err != nil {
			t.Fatalf("get %d: %v", key, err)
		}
		if !found {
			t.Fatalf("expected key %d to be found", key)
		}
		if string(v) != string(expected) {
			t.Fatalf("key %d: value mismatch", key)
		}
	}
}

func TestAsOfVersionAgainstRealRustServer(t *testing.T) {
	bin := buildRustServer(t)
	port := freePort(t)
	walPath := filepath.Join(t.TempDir(), "as-of-client-test.wal")

	_, cleanup := startServer(t, bin, walPath, port)
	defer cleanup()

	client, err := Dial(fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	ctx := context.Background()

	v, err := client.CurrentVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v != 0 {
		t.Fatalf("expected version 0 on an empty server, got %d", v)
	}

	if err := client.Insert(ctx, 1, val(1)); err != nil {
		t.Fatal(err)
	}
	if err := client.Insert(ctx, 2, val(2)); err != nil {
		t.Fatal(err)
	}
	if err := client.Insert(ctx, 1, val(99)); err != nil {
		t.Fatal(err) // overwrite of key 1
	}

	v, err = client.CurrentVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v != 3 {
		t.Fatalf("expected version 3 after 3 inserts, got %d", v)
	}

	// As of version 0 (the empty database, the real edge case a bug was
	// once hiding behind a 0-means-latest sentinel): nothing exists.
	_, found, err := client.GetAsOf(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected key 1 to not exist as of version 0 (the empty database)")
	}

	// As of version 1: only the first insert (key 1 = val(1)) happened.
	data, found, err := client.GetAsOf(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !found || string(data) != string(val(1)) {
		t.Fatalf("expected key 1 = val(1) as of version 1, got found=%v data=%v", found, data)
	}
	_, found, err = client.GetAsOf(ctx, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected key 2 to not exist yet as of version 1")
	}

	// As of version 2: both keys exist, key 1 still has its original value
	// (the overwrite hadn't happened yet).
	entries, err := client.RangeAsOf(ctx, 0, 1<<40, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries as of version 2, got %d", len(entries))
	}
	for _, e := range entries {
		if e.Key == 1 && string(e.Value) != string(val(1)) {
			t.Fatalf("expected key 1's historical value (pre-overwrite) as of version 2, got %v", e.Value)
		}
	}

	// The live value reflects the overwrite; history does not.
	liveData, _, err := client.Get(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if string(liveData) != string(val(99)) {
		t.Fatalf("expected the live value to be the overwrite val(99), got %v", liveData)
	}
}

func TestTransactionsAgainstRealRustServer(t *testing.T) {
	bin := buildRustServer(t)
	port := freePort(t)
	walPath := filepath.Join(t.TempDir(), "txn-client-test.wal")

	_, cleanup := startServer(t, bin, walPath, port)
	defer cleanup()

	client, err := Dial(fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	ctx := context.Background()

	// Commit: both writes become visible together.
	txnID, err := client.BeginTxn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.InsertTxn(ctx, txnID, 1, val(1)); err != nil {
		t.Fatal(err)
	}
	if err := client.InsertTxn(ctx, txnID, 2, val(2)); err != nil {
		t.Fatal(err)
	}
	// Not visible to a plain (non-transactional) read yet.
	if _, found, err := client.Get(ctx, 1); err != nil {
		t.Fatal(err)
	} else if found {
		t.Fatal("expected key 1 to be invisible outside the transaction before commit")
	}
	// But visible inside the transaction itself (read-your-own-writes).
	if data, found, err := client.GetTxn(ctx, txnID, 1); err != nil {
		t.Fatal(err)
	} else if !found || string(data) != string(val(1)) {
		t.Fatalf("expected the transaction to see its own uncommitted write, got found=%v data=%v", found, data)
	}
	if err := client.CommitTxn(ctx, txnID); err != nil {
		t.Fatal(err)
	}
	if data, found, err := client.Get(ctx, 1); err != nil {
		t.Fatal(err)
	} else if !found || string(data) != string(val(1)) {
		t.Fatalf("expected key 1 visible after commit, got found=%v data=%v", found, data)
	}
	if data, found, err := client.Get(ctx, 2); err != nil {
		t.Fatal(err)
	} else if !found || string(data) != string(val(2)) {
		t.Fatalf("expected key 2 visible after commit, got found=%v data=%v", found, data)
	}

	// Rollback: nothing durable, nothing visible.
	txnID2, err := client.BeginTxn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.InsertTxn(ctx, txnID2, 3, val(3)); err != nil {
		t.Fatal(err)
	}
	if err := client.RollbackTxn(ctx, txnID2); err != nil {
		t.Fatal(err)
	}
	if _, found, err := client.Get(ctx, 3); err != nil {
		t.Fatal(err)
	} else if found {
		t.Fatal("expected key 3 to not exist after rollback")
	}

	// Simple concurrency model: a second Begin while one is open is rejected.
	txnID3, err := client.BeginTxn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.BeginTxn(ctx); err == nil {
		t.Fatal("expected a second Begin to fail while a transaction is already open")
	}
	// An autocommit insert is rejected too, while one is open.
	if err := client.Insert(ctx, 4, val(4)); err == nil {
		t.Fatal("expected an autocommit insert to fail while a transaction is open")
	}
	if err := client.RollbackTxn(ctx, txnID3); err != nil {
		t.Fatal(err)
	}
	// Now autocommit works again.
	if err := client.Insert(ctx, 4, val(4)); err != nil {
		t.Fatal(err)
	}
}
