package sql

import (
	"path/filepath"
	"testing"
)

func TestCatalogCreateTableAssignsDistinctIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	cat, err := OpenCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := cat.CreateTable("a", []ColumnDef{{Name: "id", Type: ColInteger}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := cat.CreateTable("b", []ColumnDef{{Name: "id", Type: ColInteger}})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID {
		t.Fatal("expected distinct table ids")
	}
}

func TestCatalogRejectsDuplicateTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	cat, _ := OpenCatalog(path)
	_, err := cat.CreateTable("a", []ColumnDef{{Name: "id", Type: ColInteger}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cat.CreateTable("a", []ColumnDef{{Name: "id", Type: ColInteger}})
	if err == nil {
		t.Fatal("expected an error creating a table that already exists")
	}
}

func TestCatalogPersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	{
		cat, _ := OpenCatalog(path)
		_, err := cat.CreateTable("users", []ColumnDef{
			{Name: "id", Type: ColInteger},
			{Name: "name", Type: ColText},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	cat2, err := OpenCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := cat2.Table("users")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Columns) != 2 || info.Columns[1].Name != "name" || info.Columns[1].Type != ColText {
		t.Fatalf("schema did not survive reopen: %+v", info)
	}
}

func TestCatalogTableNotFound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	cat, _ := OpenCatalog(path)
	_, err := cat.Table("nonexistent")
	if err == nil {
		t.Fatal("expected an error looking up a nonexistent table")
	}
}
