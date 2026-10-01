package kvstore

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func tmpPath(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(os.TempDir(), fmt.Sprintf("go-kv-test-%s-%d.wal", name, os.Getpid()))
	_ = os.Remove(p)
	t.Cleanup(func() { _ = os.Remove(p) })
	return p
}

func TestPutGetDeleteRoundtrip(t *testing.T) {
	path := tmpPath(t, "roundtrip")
	s, replayed, stoppedEarly, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if replayed != 0 || stoppedEarly {
		t.Fatalf("fresh store should replay nothing, got replayed=%d stoppedEarly=%v", replayed, stoppedEarly)
	}

	if err := s.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put([]byte("b"), []byte("2")); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Get([]byte("a")); !ok || string(v) != "1" {
		t.Fatalf("expected a=1, got %q ok=%v", v, ok)
	}
	if s.Len() != 2 {
		t.Fatalf("expected len 2, got %d", s.Len())
	}

	if err := s.Delete([]byte("a")); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get([]byte("a")); ok {
		t.Fatal("expected a to be deleted")
	}
	if s.Len() != 1 {
		t.Fatalf("expected len 1 after delete, got %d", s.Len())
	}
}

func TestOverwriteKeepsLatestValue(t *testing.T) {
	path := tmpPath(t, "overwrite")
	s, _, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	_ = s.Put([]byte("k"), []byte("first"))
	_ = s.Put([]byte("k"), []byte("second"))
	if v, _ := s.Get([]byte("k")); string(v) != "second" {
		t.Fatalf("expected second, got %q", v)
	}
}

func TestReplayRebuildsStateAfterReopen(t *testing.T) {
	path := tmpPath(t, "replay")
	func() {
		s, _, _, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		_ = s.Put([]byte("x"), []byte("1"))
		_ = s.Put([]byte("y"), []byte("2"))
		_ = s.Delete([]byte("x"))
		_ = s.Put([]byte("z"), []byte("3"))
	}()

	s2, replayed, stoppedEarly, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if replayed != 4 {
		t.Fatalf("expected 4 replayed records, got %d", replayed)
	}
	if stoppedEarly {
		t.Fatal("clean file should not stop early")
	}
	if _, ok := s2.Get([]byte("x")); ok {
		t.Fatal("x should have been deleted")
	}
	if v, ok := s2.Get([]byte("y")); !ok || string(v) != "2" {
		t.Fatalf("expected y=2, got %q ok=%v", v, ok)
	}
	if v, ok := s2.Get([]byte("z")); !ok || string(v) != "3" {
		t.Fatalf("expected z=3, got %q ok=%v", v, ok)
	}
	if s2.Len() != 2 {
		t.Fatalf("expected len 2, got %d", s2.Len())
	}
}

// The crash test: write two good records, then append bytes that look like the
// start of a third record but never complete — simulating a crash that hit
// disk partway through a write. Recovery must restore exactly the first two
// records' effect and silently drop the torn one.
func TestCrashMidWriteIsRecoveredNotCorrupted(t *testing.T) {
	path := tmpPath(t, "crash")
	func() {
		s, _, _, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		_ = s.Put([]byte("good1"), []byte("v1"))
		_ = s.Put([]byte("good2"), []byte("v2"))
	}()

	// Append a torn record: op=Put, key_len=4, but only 2 bytes of key follow.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{opPut, 4, 0, 0, 0, 'h', 'i'}); err != nil {
		t.Fatal(err)
	}
	f.Close()

	s2, replayed, stoppedEarly, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if replayed != 2 {
		t.Fatalf("expected 2 replayed records, got %d", replayed)
	}
	if !stoppedEarly {
		t.Fatal("expected replay to detect the torn trailing record")
	}
	if v, ok := s2.Get([]byte("good1")); !ok || string(v) != "v1" {
		t.Fatalf("expected good1=v1, got %q ok=%v", v, ok)
	}
	if v, ok := s2.Get([]byte("good2")); !ok || string(v) != "v2" {
		t.Fatalf("expected good2=v2, got %q ok=%v", v, ok)
	}
	if s2.Len() != 2 {
		t.Fatalf("expected len 2, got %d", s2.Len())
	}

	// The store must still be writable after recovering from a crash.
	if err := s2.Put([]byte("good3"), []byte("v3")); err != nil {
		t.Fatal(err)
	}
	s2.Close()

	s3, _, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	if v, ok := s3.Get([]byte("good3")); !ok || string(v) != "v3" {
		t.Fatalf("expected good3=v3 after reopen, got %q ok=%v", v, ok)
	}
}

func TestChecksumCatchesBitflipCorruption(t *testing.T) {
	path := tmpPath(t, "bitflip")
	func() {
		s, _, _, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		_ = s.Put([]byte("only"), []byte("value"))
	}()

	// Flip a byte inside the already-written record's payload (simulates disk
	// bit rot, not a crash) and confirm the checksum catches it.
	f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0xFF}, 6); err != nil {
		t.Fatal(err)
	}
	f.Close()

	s2, replayed, stoppedEarly, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if replayed != 0 {
		t.Fatalf("a corrupted record must not be trusted, got replayed=%d", replayed)
	}
	if !stoppedEarly {
		t.Fatal("expected stoppedEarly on corrupted record")
	}
	if _, ok := s2.Get([]byte("only")); ok {
		t.Fatal("corrupted record's key must not be visible")
	}
}
