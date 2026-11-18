package sql

import "testing"

func TestEncodeDecodeRowRoundtrip(t *testing.T) {
	cols := []ColumnDef{
		{Name: "id", Type: ColInteger},
		{Name: "name", Type: ColText},
		{Name: "age", Type: ColInteger},
	}
	values := []Value{
		{IsInt: true, Int: 42},
		{IsInt: false, Str: "hariharan"},
		{IsInt: true, Int: 30},
	}
	encoded, err := EncodeRow(cols, values)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeRow(cols, encoded[:])
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 3 {
		t.Fatalf("expected 3 values, got %d", len(decoded))
	}
	if decoded[0].Int != 42 || decoded[1].Str != "hariharan" || decoded[2].Int != 30 {
		t.Fatalf("roundtrip mismatch: %+v", decoded)
	}
}

func TestEncodeRowRejectsWrongValueCount(t *testing.T) {
	cols := []ColumnDef{{Name: "id", Type: ColInteger}}
	_, err := EncodeRow(cols, []Value{{IsInt: true, Int: 1}, {IsInt: true, Int: 2}})
	if err == nil {
		t.Fatal("expected an error for mismatched value count")
	}
}

func TestEncodeRowRejectsTypeMismatch(t *testing.T) {
	cols := []ColumnDef{{Name: "id", Type: ColInteger}}
	_, err := EncodeRow(cols, []Value{{IsInt: false, Str: "oops"}})
	if err == nil {
		t.Fatal("expected an error: INTEGER column given a string value")
	}
}

func TestEncodeRowRejectsOversizedText(t *testing.T) {
	cols := []ColumnDef{{Name: "big", Type: ColText}}
	huge := make([]byte, RowSize+1)
	for i := range huge {
		huge[i] = 'x'
	}
	_, err := EncodeRow(cols, []Value{{IsInt: false, Str: string(huge)}})
	if err == nil {
		t.Fatal("expected an error for a value too large to fit in the fixed row size")
	}
}

func TestKeyForGivesDisjointRangesPerTable(t *testing.T) {
	k1 := KeyFor(0, 1, 100)
	k2 := KeyFor(0, 2, 100)
	if k1 == k2 {
		t.Fatal("two different tables must not produce the same key for the same primary key value")
	}
	start1, end1 := TableKeyRange(0, 1)
	if k1 < start1 || k1 > end1 {
		t.Fatalf("key %d for table 1 should fall within its own range [%d, %d]", k1, start1, end1)
	}
	start2, end2 := TableKeyRange(0, 2)
	if k1 >= start2 && k1 <= end2 {
		t.Fatal("table 1's key must not fall inside table 2's range")
	}
}

func TestKeyForGivesDisjointRangesPerDatabase(t *testing.T) {
	// Same table id, different database id — must not collide, since two
	// databases are allowed to reuse the same table-id sequence
	// independently (each database's NextTableID starts at 1).
	k1 := KeyFor(1, 1, 100)
	k2 := KeyFor(2, 1, 100)
	if k1 == k2 {
		t.Fatal("two different databases must not produce the same key for the same table id and primary key")
	}
	start1, end1 := TableKeyRange(1, 1)
	if k1 < start1 || k1 > end1 {
		t.Fatalf("key %d for db 1/table 1 should fall within its own range [%d, %d]", k1, start1, end1)
	}
	start2, end2 := TableKeyRange(2, 1)
	if k1 >= start2 && k1 <= end2 {
		t.Fatal("db 1's key must not fall inside db 2's range")
	}
}
