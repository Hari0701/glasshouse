package sql

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// Catalog tracks table schemas and the numeric table id each table name maps
// to. v0.3 simplification, stated honestly: persisted as a plain JSON
// sidecar file next to the WAL, not through the real storage engine itself.
// CREATE TABLE is rare compared to INSERT/SELECT, so this is a reasonable
// place to cut scope for now — making the catalog itself live inside the
// WAL/B+tree (so it gets the same crash-recovery guarantees as row data) is
// real future work, tracked here rather than silently assumed done.
type Catalog struct {
	mu     sync.Mutex
	path   string
	Tables map[string]*TableInfo `json:"tables"`
	NextID uint16                `json:"next_id"`
}

type TableInfo struct {
	ID      uint16      `json:"id"`
	Columns []ColumnDef `json:"columns"`
}

// tableIDBits is how many of a storage key's 64 bits are reserved for the
// table id (the rest hold the row's primary key value). 16 bits is 65535
// possible tables — generous for a toy database; the remaining 48 bits cap a
// primary key at ~281 trillion, also generous. See KeyFor below.
const tableIDBits = 16

func OpenCatalog(path string) (*Catalog, error) {
	c := &Catalog{path: path, Tables: map[string]*TableInfo{}, NextID: 1}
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

// CreateTable registers a new table and persists the catalog. Returns an
// error if the table already exists.
func (c *Catalog) CreateTable(name string, columns []ColumnDef) (*TableInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.Tables[name]; exists {
		return nil, fmt.Errorf("table %q already exists", name)
	}
	info := &TableInfo{ID: c.NextID, Columns: columns}
	c.NextID++
	c.Tables[name] = info
	if err := c.save(); err != nil {
		return nil, err
	}
	return info, nil
}

func (c *Catalog) Table(name string) (*TableInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, ok := c.Tables[name]
	if !ok {
		return nil, fmt.Errorf("no such table: %q", name)
	}
	return info, nil
}

// KeyFor computes the storage-engine key for a row with primary key pk in
// table tableID: the table id occupies the high bits, the primary key value
// the low bits, so every table gets its own disjoint, contiguous range of
// the shared B+ tree keyspace (which is exactly what makes a full-table-scan
// a single Range call over [KeyFor(id,0), KeyFor(id+1,0)-1]).
func KeyFor(tableID uint16, pk int64) uint64 {
	return uint64(tableID)<<(64-tableIDBits) | uint64(pk)
}

// TableKeyRange returns the inclusive [start, end] key range that covers
// every possible row of tableID, regardless of how many rows actually exist.
func TableKeyRange(tableID uint16) (start, end uint64) {
	start = uint64(tableID) << (64 - tableIDBits)
	end = (uint64(tableID)+1)<<(64-tableIDBits) - 1
	return
}
