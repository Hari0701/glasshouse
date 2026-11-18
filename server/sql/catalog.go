package sql

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// Catalog tracks databases, and within each database, table schemas and the
// numeric table id each table name maps to. Adds a real database layer
// (CREATE DATABASE / USE) on top of v0.3's single flat table namespace,
// since a single global table namespace doesn't match how any real SQL
// database actually works.
//
// Persisted as a plain JSON sidecar file next to the WAL — the same stated
// v0.3 simplification as before: making the catalog itself live inside the
// WAL/B+tree (so it gets the same crash-recovery guarantees as row data) is
// real future work, tracked here rather than silently assumed done.
type Catalog struct {
	mu        sync.Mutex
	path      string
	Databases map[string]*Database `json:"databases"`
	NextDBID  uint8                `json:"next_db_id"`
}

// Database is one namespace of tables, each with its own table-id space.
type Database struct {
	ID          uint8                 `json:"id"`
	Tables      map[string]*TableInfo `json:"tables"`
	NextTableID uint16                `json:"next_table_id"`
	Triggers    map[string][]*Trigger `json:"triggers,omitempty"` // keyed by table name
}

type TableInfo struct {
	ID      uint16      `json:"id"`
	Columns []ColumnDef `json:"columns"`
}

// Key layout: a storage key's 64 bits split three ways, high to low:
// database id, table id, primary key value. dbIDBits=8 (256 databases),
// tableIDBits=16 (65535 tables per database) — both generous for a toy
// database — leaving 40 bits (~1.09 trillion) for the primary key, still
// generous. See KeyFor below.
const dbIDBits = 8
const tableIDBits = 16
const pkBits = 64 - dbIDBits - tableIDBits

func OpenCatalog(path string) (*Catalog, error) {
	c := &Catalog{path: path, Databases: map[string]*Database{}, NextDBID: 1}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, fmt.Errorf("corrupt catalog file %s: %w", path, err)
	}
	return c, nil
}

func (c *Catalog) save() error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(c.path, data, 0o644)
}

// CreateDatabase registers a new, empty database and persists the catalog.
func (c *Catalog) CreateDatabase(name string) (*Database, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.Databases[name]; exists {
		return nil, fmt.Errorf("database %q already exists", name)
	}
	if c.NextDBID == 0 {
		// NextDBID wrapped past 255 — out of the 256 databases this toy's
		// 8-bit id space supports. A real limit, stated rather than
		// silently overflowing into id 0 (which would collide with the
		// first database ever created).
		return nil, fmt.Errorf("no database ids remain (limit: %d databases)", 1<<dbIDBits)
	}
	db := &Database{ID: c.NextDBID, Tables: map[string]*TableInfo{}, NextTableID: 1}
	c.NextDBID++
	c.Databases[name] = db
	if err := c.save(); err != nil {
		return nil, err
	}
	return db, nil
}

func (c *Catalog) Database(name string) (*Database, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	db, ok := c.Databases[name]
	if !ok {
		return nil, fmt.Errorf("no such database: %q", name)
	}
	return db, nil
}

// CreateTable registers a new table inside database dbName and persists the
// catalog. Returns an error if the database doesn't exist or the table
// already exists within it.
func (c *Catalog) CreateTable(dbName, tableName string, columns []ColumnDef) (*TableInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	db, ok := c.Databases[dbName]
	if !ok {
		return nil, fmt.Errorf("no such database: %q", dbName)
	}
	if _, exists := db.Tables[tableName]; exists {
		return nil, fmt.Errorf("table %q already exists in database %q", tableName, dbName)
	}
	info := &TableInfo{ID: db.NextTableID, Columns: columns}
	db.NextTableID++
	db.Tables[tableName] = info
	if err := c.save(); err != nil {
		return nil, err
	}
	return info, nil
}

func (c *Catalog) Table(dbName, tableName string) (*TableInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	db, ok := c.Databases[dbName]
	if !ok {
		return nil, fmt.Errorf("no such database: %q", dbName)
	}
	info, ok := db.Tables[tableName]
	if !ok {
		return nil, fmt.Errorf("no such table: %q (in database %q)", tableName, dbName)
	}
	return info, nil
}

// AddTrigger registers trig on dbName.tableName and persists the catalog.
func (c *Catalog) AddTrigger(dbName, tableName string, trig *Trigger) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	db, ok := c.Databases[dbName]
	if !ok {
		return fmt.Errorf("no such database: %q", dbName)
	}
	if _, ok := db.Tables[tableName]; !ok {
		return fmt.Errorf("no such table: %q (in database %q)", tableName, dbName)
	}
	for _, existing := range db.Triggers[tableName] {
		if existing.Name == trig.Name {
			return fmt.Errorf("trigger %q already exists on table %q", trig.Name, tableName)
		}
	}
	if db.Triggers == nil {
		db.Triggers = map[string][]*Trigger{}
	}
	db.Triggers[tableName] = append(db.Triggers[tableName], trig)
	return c.save()
}

// TriggersFor returns the AFTER INSERT triggers registered on dbName.tableName.
func (c *Catalog) TriggersFor(dbName, tableName string) ([]*Trigger, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	db, ok := c.Databases[dbName]
	if !ok {
		return nil, fmt.Errorf("no such database: %q", dbName)
	}
	return db.Triggers[tableName], nil
}

// KeyFor computes the storage-engine key for a row with primary key pk in
// table tableID of database dbID: the database id occupies the highest
// bits, then the table id, then the primary key value — so every
// (database, table) pair gets its own disjoint, contiguous range of the
// shared B+ tree keyspace (which is exactly what makes a full-table-scan a
// single Range call over [start, end], see TableKeyRange).
func KeyFor(dbID uint8, tableID uint16, pk int64) uint64 {
	return uint64(dbID)<<(64-dbIDBits) | uint64(tableID)<<pkBits | uint64(pk)
}

// TableKeyRange returns the inclusive [start, end] key range that covers
// every possible row of (dbID, tableID), regardless of how many rows
// actually exist.
func TableKeyRange(dbID uint8, tableID uint16) (start, end uint64) {
	base := uint64(dbID)<<(64-dbIDBits) | uint64(tableID)<<pkBits
	start = base
	end = base | (uint64(1)<<pkBits - 1)
	return
}
