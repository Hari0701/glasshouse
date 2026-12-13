// Package ffistore is the in-process alternative to server.Client: it
// implements sql.Store by calling directly into storage/src/ffi.rs via
// cgo — same process, same address space, no gRPC, no TCP, no
// serialization, no second process. Built specifically because the
// published v0.5 benchmark (benchmarks/db-benchmark.md) found the gRPC
// round trip was the dominant cost in every workload; this gives
// glasshouse the same "embedded" option SQLite has for local use. The real
// client-server path (server.Client, over gRPC) is unchanged and still the
// right choice for anything remote — see docs/architecture.md.
package ffistore

/*
#cgo CFLAGS: -I${SRCDIR}/../../storage/include
#cgo LDFLAGS: -L${SRCDIR}/../../storage/target/release -lstorage -Wl,-rpath,${SRCDIR}/../../storage/target/release
#include "glasshouse.h"
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"fmt"
	"unsafe"

	"glasshouse/server/sql"
)

// ValueSize must match storage/src/page.rs's VALUE_SIZE. Read from the
// library itself at Open time (goValueSize) rather than hardcoded, so a
// drift between the two sides fails loudly instead of silently corrupting
// data.
var ValueSize = int(C.glasshouse_value_size())

// Entry mirrors server.Client's own alias — one shared type with sql.Entry
// so *Store satisfies sql.Store without a second, structurally-identical
// type.
type Entry = sql.Entry

// Store is the in-process, cgo-backed implementation of sql.Store.
type Store struct {
	handle *C.GlasshouseHandle
}

// takeErr converts a C error pointer into a Go error and frees it. Returns
// nil if errOut is NULL (no error).
func takeErr(errOut *C.char) error {
	if errOut == nil {
		return nil
	}
	msg := C.GoString(errOut)
	C.glasshouse_free_string(errOut)
	return fmt.Errorf("%s", msg)
}

// Open opens (or creates) a database at walPath, in this same process —
// not a separate server to dial. bufferPoolCapacity is the same tuning
// knob storage.Database::open takes.
func Open(walPath string, bufferPoolCapacity int) (*Store, error) {
	cPath := C.CString(walPath)
	defer C.free(unsafe.Pointer(cPath))

	var errOut *C.char
	handle := C.glasshouse_open(cPath, C.size_t(bufferPoolCapacity), &errOut)
	if handle == nil {
		return nil, fmt.Errorf("ffistore: open failed: %w", takeErr(errOut))
	}
	return &Store{handle: handle}, nil
}

func (s *Store) Close() error {
	C.glasshouse_close(s.handle)
	s.handle = nil
	return nil
}

func (s *Store) checkValue(value []byte) (*C.uint8_t, error) {
	if len(value) != ValueSize {
		return nil, fmt.Errorf("value must be exactly %d bytes, got %d", ValueSize, len(value))
	}
	return (*C.uint8_t)(unsafe.Pointer(&value[0])), nil
}

func (s *Store) Insert(_ context.Context, key uint64, value []byte) error {
	vptr, err := s.checkValue(value)
	if err != nil {
		return err
	}
	var errOut *C.char
	rc := C.glasshouse_insert(s.handle, C.uint64_t(key), vptr, C.size_t(len(value)), &errOut)
	if rc != 0 {
		return takeErr(errOut)
	}
	return nil
}

func (s *Store) Get(_ context.Context, key uint64) ([]byte, bool, error) {
	out := make([]byte, ValueSize)
	var found C.int
	var errOut *C.char
	rc := C.glasshouse_get(s.handle, C.uint64_t(key), (*C.uint8_t)(unsafe.Pointer(&out[0])), &found, &errOut)
	if rc != 0 {
		return nil, false, takeErr(errOut)
	}
	if found == 0 {
		return nil, false, nil
	}
	return out, true, nil
}

// unpackEntries parses the flat (key, value) buffer glasshouse_range (and
// its AS OF / txn variants) returns, then frees it — ownership was passed
// to Go by the Rust side, so this is the one place that frees it.
func unpackEntries(buf *C.uint8_t, count C.size_t) []Entry {
	defer C.glasshouse_free_buffer(buf, count)
	if buf == nil || count == 0 {
		return nil
	}
	recordLen := 8 + ValueSize
	raw := C.GoBytes(unsafe.Pointer(buf), C.int(int(count)*recordLen))
	out := make([]Entry, count)
	for i := 0; i < int(count); i++ {
		off := i * recordLen
		key := uint64(raw[off]) | uint64(raw[off+1])<<8 | uint64(raw[off+2])<<16 | uint64(raw[off+3])<<24 |
			uint64(raw[off+4])<<32 | uint64(raw[off+5])<<40 | uint64(raw[off+6])<<48 | uint64(raw[off+7])<<56
		value := make([]byte, ValueSize)
		copy(value, raw[off+8:off+recordLen])
		out[i] = Entry{Key: key, Value: value}
	}
	return out
}

func (s *Store) Range(_ context.Context, startKey, endKey uint64) ([]Entry, error) {
	var count C.size_t
	var errOut *C.char
	buf := C.glasshouse_range(s.handle, C.uint64_t(startKey), C.uint64_t(endKey), &count, &errOut)
	if buf == nil && errOut != nil {
		return nil, takeErr(errOut)
	}
	return unpackEntries(buf, count), nil
}

func (s *Store) GetAsOf(_ context.Context, key, version uint64) ([]byte, bool, error) {
	out := make([]byte, ValueSize)
	var found C.int
	var errOut *C.char
	rc := C.glasshouse_get_as_of(s.handle, C.uint64_t(key), C.uint64_t(version), (*C.uint8_t)(unsafe.Pointer(&out[0])), &found, &errOut)
	if rc != 0 {
		return nil, false, takeErr(errOut)
	}
	if found == 0 {
		return nil, false, nil
	}
	return out, true, nil
}

func (s *Store) RangeAsOf(_ context.Context, startKey, endKey, version uint64) ([]Entry, error) {
	var count C.size_t
	var errOut *C.char
	buf := C.glasshouse_range_as_of(s.handle, C.uint64_t(startKey), C.uint64_t(endKey), C.uint64_t(version), &count, &errOut)
	if buf == nil && errOut != nil {
		return nil, takeErr(errOut)
	}
	return unpackEntries(buf, count), nil
}

func (s *Store) CurrentVersion(_ context.Context) (uint64, error) {
	var version C.uint64_t
	var errOut *C.char
	rc := C.glasshouse_current_version(s.handle, &version, &errOut)
	if rc != 0 {
		return 0, takeErr(errOut)
	}
	return uint64(version), nil
}

func (s *Store) BeginTxn(_ context.Context) (uint64, error) {
	var id C.uint64_t
	var errOut *C.char
	rc := C.glasshouse_begin_txn(s.handle, &id, &errOut)
	if rc != 0 {
		return 0, takeErr(errOut)
	}
	return uint64(id), nil
}

func (s *Store) InsertTxn(_ context.Context, txnID, key uint64, value []byte) error {
	vptr, err := s.checkValue(value)
	if err != nil {
		return err
	}
	var errOut *C.char
	rc := C.glasshouse_insert_txn(s.handle, C.uint64_t(txnID), C.uint64_t(key), vptr, C.size_t(len(value)), &errOut)
	if rc != 0 {
		return takeErr(errOut)
	}
	return nil
}

func (s *Store) GetTxn(_ context.Context, txnID, key uint64) ([]byte, bool, error) {
	out := make([]byte, ValueSize)
	var found C.int
	var errOut *C.char
	rc := C.glasshouse_get_txn(s.handle, C.uint64_t(txnID), C.uint64_t(key), (*C.uint8_t)(unsafe.Pointer(&out[0])), &found, &errOut)
	if rc != 0 {
		return nil, false, takeErr(errOut)
	}
	if found == 0 {
		return nil, false, nil
	}
	return out, true, nil
}

func (s *Store) RangeTxn(_ context.Context, txnID, startKey, endKey uint64) ([]Entry, error) {
	var count C.size_t
	var errOut *C.char
	buf := C.glasshouse_range_txn(s.handle, C.uint64_t(txnID), C.uint64_t(startKey), C.uint64_t(endKey), &count, &errOut)
	if buf == nil && errOut != nil {
		return nil, takeErr(errOut)
	}
	return unpackEntries(buf, count), nil
}

func (s *Store) CommitTxn(_ context.Context, txnID uint64) error {
	var errOut *C.char
	rc := C.glasshouse_commit_txn(s.handle, C.uint64_t(txnID), &errOut)
	if rc != 0 {
		return takeErr(errOut)
	}
	return nil
}

func (s *Store) RollbackTxn(_ context.Context, txnID uint64) error {
	var errOut *C.char
	rc := C.glasshouse_rollback_txn(s.handle, C.uint64_t(txnID), &errOut)
	if rc != 0 {
		return takeErr(errOut)
	}
	return nil
}
