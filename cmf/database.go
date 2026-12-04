/*
==================================================================================
Conflict Mitigation Framework (CMF) - Near-RT RIC Database access.

"Data stored by CMF is kept in the Near-RT RIC's Database, which is accessible
via the Shared Data Layer (SDL)" (Adamczyk & Kliks, 2023). Database abstracts
that access so the CD Agent logic can run against SDL in production (see
package sdlstore) and against MemoryDatabase in unit tests.
==================================================================================
*/

package cmf

import (
	"encoding/json"
	"sort"
	"strconv"
	"sync"
)

// Database is the Near-RT RIC Database as seen by the CMF: a set of tables of
// JSON records keyed by recordId. It is the target of the Store (DCD2, ICD4,
// ImCD6) and FetchAll (DCD3, ICD2, ICD5, ImCD2, ImCD4, ImCD7) commands.
type Database interface {
	// Store writes (or overwrites) a record.
	Store(table, recordID string, content json.RawMessage) error
	// FetchAll returns every record of a table, ordered by recordId.
	FetchAll(table string) ([]Record, error)
	// Remove deletes records; unknown ids are ignored.
	Remove(table string, recordIDs ...string) error
}

// SortRecords orders records by recordId, numerically when both ids are
// numeric, lexically otherwise.
func SortRecords(records []Record) {
	sort.SliceStable(records, func(i, j int) bool {
		a, errA := strconv.ParseUint(records[i].RecordID, 10, 64)
		b, errB := strconv.ParseUint(records[j].RecordID, 10, 64)
		if errA == nil && errB == nil {
			return a < b
		}
		return records[i].RecordID < records[j].RecordID
	})
}

// MemoryDatabase is a process-local Database, used for tests and for running
// the CMF without a Near-RT RIC Database (controls.db.backend = "memory").
type MemoryDatabase struct {
	mu     sync.RWMutex
	tables map[string]map[string]json.RawMessage
}

// NewMemoryDatabase returns an empty MemoryDatabase.
func NewMemoryDatabase() *MemoryDatabase {
	return &MemoryDatabase{tables: make(map[string]map[string]json.RawMessage)}
}

// Store implements Database.
func (d *MemoryDatabase) Store(table, recordID string, content json.RawMessage) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, ok := d.tables[table]
	if !ok {
		t = make(map[string]json.RawMessage)
		d.tables[table] = t
	}
	t[recordID] = append(json.RawMessage(nil), content...)
	return nil
}

// FetchAll implements Database.
func (d *MemoryDatabase) FetchAll(table string) ([]Record, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	t := d.tables[table]
	out := make([]Record, 0, len(t))
	for id, c := range t {
		out = append(out, Record{RecordID: id, Content: append(json.RawMessage(nil), c...)})
	}
	SortRecords(out)
	return out, nil
}

// Remove implements Database.
func (d *MemoryDatabase) Remove(table string, recordIDs ...string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.tables[table]
	for _, id := range recordIDs {
		delete(t, id)
	}
	return nil
}
