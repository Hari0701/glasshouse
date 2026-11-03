package sql

import (
	"encoding/binary"
	"fmt"
)

// RowSize must match storage/src/page.rs's VALUE_SIZE (256 as of v0.3). Kept
// as its own named constant here rather than importing the server package,
// to keep this package free of a dependency on the gRPC client — sql/ only
// knows how to turn rows into bytes, not how those bytes get stored.
const RowSize = 256

// EncodeRow packs values (in schema column order) into a fixed RowSize byte
// array. INTEGER -> 8 bytes LE. TEXT -> [2 bytes LE length][bytes], and the
// whole row must fit in RowSize total — a real engine's variable-length
// slotted pages wouldn't have this ceiling; v0.3's fixed-size pages do, and
// this returns a clear error rather than silently truncating a row that's
// too big.
func EncodeRow(columns []ColumnDef, values []Value) ([RowSize]byte, error) {
	var out [RowSize]byte
	if len(values) != len(columns) {
		return out, fmt.Errorf("expected %d values, got %d", len(columns), len(values))
	}
	off := 0
	for i, col := range columns {
		v := values[i]
		switch col.Type {
		case ColInteger:
			if !v.IsInt {
				return out, fmt.Errorf("column %q is INTEGER, got a string value", col.Name)
			}
			if off+8 > RowSize {
				return out, fmt.Errorf("row too large to fit in %d bytes (v0.3's fixed row size)", RowSize)
			}
			binary.LittleEndian.PutUint64(out[off:off+8], uint64(v.Int))
			off += 8
		case ColText:
			if v.IsInt {
				return out, fmt.Errorf("column %q is TEXT, got an integer value", col.Name)
			}
			strBytes := []byte(v.Str)
			if off+2+len(strBytes) > RowSize {
				return out, fmt.Errorf(
					"row too large to fit in %d bytes (v0.3's fixed row size); column %q alone needs %d bytes",
					RowSize, col.Name, len(strBytes),
				)
			}
			binary.LittleEndian.PutUint16(out[off:off+2], uint16(len(strBytes)))
			off += 2
			copy(out[off:off+len(strBytes)], strBytes)
			off += len(strBytes)
		}
	}
	return out, nil
}

// DecodeRow is EncodeRow's inverse: given the schema (so it knows each
// column's type and therefore its width), reconstructs the original values.
func DecodeRow(columns []ColumnDef, data []byte) ([]Value, error) {
	if len(data) != RowSize {
		return nil, fmt.Errorf("expected %d bytes, got %d", RowSize, len(data))
	}
	values := make([]Value, len(columns))
	off := 0
	for i, col := range columns {
		switch col.Type {
		case ColInteger:
			if off+8 > RowSize {
				return nil, fmt.Errorf("row data too short for column %q", col.Name)
			}
			n := binary.LittleEndian.Uint64(data[off : off+8])
			values[i] = Value{IsInt: true, Int: int64(n)}
			off += 8
		case ColText:
			if off+2 > RowSize {
				return nil, fmt.Errorf("row data too short for column %q's length prefix", col.Name)
			}
			strLen := int(binary.LittleEndian.Uint16(data[off : off+2]))
			off += 2
			if off+strLen > RowSize {
				return nil, fmt.Errorf("row data too short for column %q's %d-byte value", col.Name, strLen)
			}
			values[i] = Value{IsInt: false, Str: string(data[off : off+strLen])}
			off += strLen
		}
	}
	return values, nil
}
