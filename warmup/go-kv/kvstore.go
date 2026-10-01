// Package kvstore is the Go half of the v0.0 warm-up: the same toy key-value
// store with a write-ahead log as warmup/rust-kv, built independently in Go to
// learn the language, not to reuse the Rust code.
//
// The on-disk WAL format is deliberately identical to the Rust version's:
//
//	[1 byte op][4 bytes key_len LE][key][4 bytes value_len LE][value][4 bytes crc32 LE]
//
// op is 0 for Put, 1 for Delete (a Delete record carries value_len=0, no value
// bytes). The crc32 is the standard IEEE polynomial over everything before it,
// which Go's hash/crc32 computes directly (crc32.ChecksumIEEE) — so a WAL file
// written by one implementation can, in principle, be replayed by the other.
// That's not a goal of this warm-up, just a nice side effect of picking the
// same well-known checksum on both sides.
package kvstore

import (
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
)

const (
	opPut    byte = 0
	opDelete byte = 1
)

// Store is an in-memory map kept durable by a write-ahead log. Every Put/Delete
// appends a record and fsyncs before returning, so a crash right after a call
// returns can never lose that write.
type Store struct {
	wal *os.File
	m   map[string][]byte
}

// Open opens (or creates) the WAL at path and replays every valid record to
// rebuild the in-memory map. replayed is how many records were applied;
// stoppedEarly is true if replay stopped because of a torn or corrupt trailing
// record — the expected shape of "a crash happened mid-write," not an error.
func Open(path string) (store *Store, replayed int, stoppedEarly bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, 0, false, err
	}

	m := make(map[string][]byte)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, 0, false, err
	}

	for {
		posBefore, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			f.Close()
			return nil, 0, false, err
		}
		rec, ok, err := tryDecodeOne(f)
		if err != nil {
			f.Close()
			return nil, 0, false, err
		}
		if !ok {
			end, err := f.Seek(0, io.SeekEnd)
			if err != nil {
				f.Close()
				return nil, 0, false, err
			}
			stoppedEarly = end > posBefore
			if stoppedEarly {
				// A torn/corrupt record is lingering garbage, not data: truncate
				// the file back to the last valid record boundary. Otherwise a
				// future append would land after the garbage, and the NEXT replay
				// would stop at the garbage before ever reaching that new record.
				if err := f.Truncate(posBefore); err != nil {
					f.Close()
					return nil, 0, false, err
				}
			}
			break
		}
		if rec.op == opPut {
			m[string(rec.key)] = rec.value
		} else {
			delete(m, string(rec.key))
		}
		replayed++
	}

	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return nil, 0, false, err
	}

	return &Store{wal: f, m: m}, replayed, stoppedEarly, nil
}

// Put inserts or overwrites key with value. Durable once this returns nil.
func (s *Store) Put(key, value []byte) error {
	if err := appendRecord(s.wal, opPut, key, value); err != nil {
		return err
	}
	// copy, so later mutation of the caller's slice can't corrupt our map
	v := append([]byte(nil), value...)
	s.m[string(key)] = v
	return nil
}

// Delete removes key, if present. A no-op delete still appends a WAL record —
// the absence is itself a fact worth recording for crash recovery.
func (s *Store) Delete(key []byte) error {
	if err := appendRecord(s.wal, opDelete, key, nil); err != nil {
		return err
	}
	delete(s.m, string(key))
	return nil
}

// Get reads key from the in-memory map. It never touches disk — the map is
// always kept in sync with the WAL by Put/Delete/Open's replay.
func (s *Store) Get(key []byte) ([]byte, bool) {
	v, ok := s.m[string(key)]
	return v, ok
}

// Len returns the number of live keys currently in the store.
func (s *Store) Len() int {
	return len(s.m)
}

// Close closes the underlying WAL file.
func (s *Store) Close() error {
	return s.wal.Close()
}

func appendRecord(f *os.File, op byte, key, value []byte) error {
	body := encodeBody(op, key, value)
	checksum := crc32.ChecksumIEEE(body)
	record := make([]byte, 0, len(body)+4)
	record = append(record, body...)
	record = binary.LittleEndian.AppendUint32(record, checksum)

	if _, err := f.Write(record); err != nil {
		return err
	}
	return f.Sync() // the whole point: on disk before we return
}

func encodeBody(op byte, key, value []byte) []byte {
	body := make([]byte, 0, 1+4+len(key)+4+len(value))
	body = append(body, op)
	body = binary.LittleEndian.AppendUint32(body, uint32(len(key)))
	body = append(body, key...)
	if op == opPut {
		body = binary.LittleEndian.AppendUint32(body, uint32(len(value)))
		body = append(body, value...)
	} else {
		body = binary.LittleEndian.AppendUint32(body, 0)
	}
	return body
}

type record struct {
	op    byte
	key   []byte
	value []byte
}

// readUpTo reads exactly n bytes, or fewer if the file ends first (a crash can
// truncate a record mid-write). ok=false with a non-empty short read as well as
// a clean EOF both mean "could not read n bytes" — the caller treats either as
// "stop replay here."
func readUpTo(f *os.File, n int) (buf []byte, ok bool, err error) {
	buf = make([]byte, n)
	read := 0
	for read < n {
		k, rerr := f.Read(buf[read:])
		read += k
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return nil, false, rerr
		}
		if k == 0 {
			break
		}
	}
	if read < n {
		return buf[:read], false, nil
	}
	return buf, true, nil
}

// tryDecodeOne tries to decode exactly one record at the file's current
// position. ok=false (with err=nil) means end-of-file or a torn/invalid record
// — either way, replay should stop here, not treat it as a hard error.
func tryDecodeOne(f *os.File) (rec record, ok bool, err error) {
	opBuf, got, err := readUpTo(f, 1)
	if err != nil {
		return record{}, false, err
	}
	if !got || len(opBuf) != 1 {
		return record{}, false, nil
	}
	op := opBuf[0]
	if op != opPut && op != opDelete {
		return record{}, false, nil
	}

	keyLenBuf, got, err := readUpTo(f, 4)
	if err != nil {
		return record{}, false, err
	}
	if !got {
		return record{}, false, nil
	}
	keyLen := int(binary.LittleEndian.Uint32(keyLenBuf))

	key, got, err := readUpTo(f, keyLen)
	if err != nil {
		return record{}, false, err
	}
	if !got || len(key) != keyLen {
		return record{}, false, nil
	}

	valueLenBuf, got, err := readUpTo(f, 4)
	if err != nil {
		return record{}, false, err
	}
	if !got {
		return record{}, false, nil
	}
	valueLen := int(binary.LittleEndian.Uint32(valueLenBuf))

	var value []byte
	if op == opPut {
		value, got, err = readUpTo(f, valueLen)
		if err != nil {
			return record{}, false, err
		}
		if !got || len(value) != valueLen {
			return record{}, false, nil
		}
	}

	crcBuf, got, err := readUpTo(f, 4)
	if err != nil {
		return record{}, false, err
	}
	if !got || len(crcBuf) != 4 {
		return record{}, false, nil
	}
	storedCRC := binary.LittleEndian.Uint32(crcBuf)

	body := encodeBody(op, key, value)
	if crc32.ChecksumIEEE(body) != storedCRC {
		return record{}, false, nil // checksum mismatch -> torn or corrupt, stop here
	}

	return record{op: op, key: key, value: value}, true, nil
}
