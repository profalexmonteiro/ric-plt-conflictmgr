/*
==================================================================================
SDL-backed CMF Database.

Each CMF table is kept in its own SDL namespace (<prefix>.<table>), one key
per recordId, the value being the record content as JSON. The KV interface
is satisfied by *xapp.SDLStorage of the xapp-frame, so this package does not
need cgo/RMR and can be unit tested with an in-memory fake.
==================================================================================
*/

package sdlstore

import (
	"encoding/json"
	"fmt"

	"conflict-manager/cmf"
)

// KV is the subset of xapp.SDLStorage used here.
type KV interface {
	Store(namespace string, key string, value interface{}) error
	MRead(namespace string, keys []string) (map[string]interface{}, error)
	ReadAllKeys(namespace string) ([]string, error)
	Delete(namespace string, keys []string) error
}

// Database implements cmf.Database on SDL.
type Database struct {
	kv     KV
	prefix string
}

// New returns a Database using namespaces "<prefix>.<table>".
func New(kv KV, prefix string) *Database {
	if prefix == "" {
		prefix = "conflictmgr"
	}
	return &Database{kv: kv, prefix: prefix}
}

func (d *Database) ns(table string) string { return d.prefix + "." + table }

// Store implements cmf.Database.
func (d *Database) Store(table, recordID string, content json.RawMessage) error {
	return d.kv.Store(d.ns(table), recordID, string(content))
}

// FetchAll implements cmf.Database.
func (d *Database) FetchAll(table string) ([]cmf.Record, error) {
	keys, err := d.kv.ReadAllKeys(d.ns(table))
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return []cmf.Record{}, nil
	}
	vals, err := d.kv.MRead(d.ns(table), keys)
	if err != nil {
		return nil, err
	}
	out := make([]cmf.Record, 0, len(vals))
	for _, k := range keys {
		v, ok := vals[k]
		if !ok || v == nil {
			continue // removed concurrently
		}
		var raw []byte
		switch x := v.(type) {
		case string:
			raw = []byte(x)
		case []byte:
			raw = x
		default:
			return nil, fmt.Errorf("SDL %s/%s: unexpected value type %T", d.ns(table), k, v)
		}
		if !json.Valid(raw) {
			return nil, fmt.Errorf("SDL %s/%s: invalid JSON", d.ns(table), k)
		}
		out = append(out, cmf.Record{RecordID: k, Content: json.RawMessage(raw)})
	}
	cmf.SortRecords(out)
	return out, nil
}

// Remove implements cmf.Database.
func (d *Database) Remove(table string, recordIDs ...string) error {
	if len(recordIDs) == 0 {
		return nil
	}
	return d.kv.Delete(d.ns(table), recordIDs)
}
