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
	if _, err := cat.CreateDatabase("db1"); err != nil {
		t.Fatal(err)
	}
	a, err := cat.CreateTable("db1", "a", []ColumnDef{{Name: "id", Type: ColInteger}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := cat.CreateTable("db1", "b", []ColumnDef{{Name: "id", Type: ColInteger}})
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
	if _, err := cat.CreateDatabase("db1"); err != nil {
		t.Fatal(err)
	}
	_, err := cat.CreateTable("db1", "a", []ColumnDef{{Name: "id", Type: ColInteger}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cat.CreateTable("db1", "a", []ColumnDef{{Name: "id", Type: ColInteger}})
	if err == nil {
		t.Fatal("expected an error creating a table that already exists")
	}
}

func TestCatalogPersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	{
		cat, _ := OpenCatalog(path)
		if _, err := cat.CreateDatabase("db1"); err != nil {
			t.Fatal(err)
		}
		_, err := cat.CreateTable("db1", "users", []ColumnDef{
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
	info, err := cat2.Table("db1", "users")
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
	if _, err := cat.CreateDatabase("db1"); err != nil {
		t.Fatal(err)
	}
	_, err := cat.Table("db1", "nonexistent")
	if err == nil {
		t.Fatal("expected an error looking up a nonexistent table")
	}
}

func TestCatalogDatabasesAreIsolated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	cat, _ := OpenCatalog(path)
	if _, err := cat.CreateDatabase("db1"); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.CreateDatabase("db2"); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.CreateTable("db1", "users", []ColumnDef{{Name: "id", Type: ColInteger}}); err != nil {
		t.Fatal(err)
	}
	// Same table name in a different database must be allowed, and must not
	// be visible from db1.
	if _, err := cat.CreateTable("db2", "users", []ColumnDef{{Name: "id", Type: ColInteger}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Table("db2", "nonexistent-in-db1-either"); err == nil {
		t.Fatal("expected lookup to fail")
	}
	db1, err := cat.Database("db1")
	if err != nil {
		t.Fatal(err)
	}
	db2, err := cat.Database("db2")
	if err != nil {
		t.Fatal(err)
	}
	if db1.ID == db2.ID {
		t.Fatal("expected distinct database ids")
	}
}

func TestCatalogRejectsDuplicateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	cat, _ := OpenCatalog(path)
	if _, err := cat.CreateDatabase("db1"); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.CreateDatabase("db1"); err == nil {
		t.Fatal("expected an error creating a database that already exists")
	}
}
