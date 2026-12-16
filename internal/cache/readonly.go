package cache

import (
	"encoding/json"
	"sync"
	"time"
)

// ReadOnlyStore is a Store over another Store that it never changes. Reads go
// to the base. Writes and removals stay in this process.
//
// It is for a report that reads the deployment's cache. The cached* helpers
// write what they fetch, so without this wrapper a report about last season
// would rewrite entries that the scheduled jobs depend on.
type ReadOnlyStore struct {
	base   Store
	anyAge func(key string) bool

	mu      sync.Mutex
	overlay map[string][]byte
	removed map[string]bool
}

// NewReadOnlyStore wraps base. When anyAge returns true for a key, its entry
// is served as if it was fetched now, so the TTL of the caller does not reject
// it. Use that only for data about a closed period, where an old copy is the
// correct copy. A nil anyAge leaves each TTL in force.
func NewReadOnlyStore(base Store, anyAge func(key string) bool) *ReadOnlyStore {
	return &ReadOnlyStore{
		base: base, anyAge: anyAge,
		overlay: map[string][]byte{}, removed: map[string]bool{},
	}
}

// Get returns the in-process copy if there is one, and otherwise reads the
// base once and keeps the result.
func (s *ReadOnlyStore) Get(key string) ([]byte, bool, error) {
	s.mu.Lock()
	data, ok := s.overlay[key]
	gone := s.removed[key]
	s.mu.Unlock()
	if ok {
		return data, true, nil
	}
	if gone {
		return nil, false, nil
	}

	// The lock is not held here: a base read can be a network round trip, and
	// the review reads many entries at the same time.
	data, found, err := s.base.Get(key)
	if err != nil || !found {
		return nil, false, err
	}
	if s.anyAge != nil && s.anyAge(key) {
		if fresh, err := restamp(data, time.Now()); err == nil {
			data = fresh
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if newer, ok := s.overlay[key]; ok {
		return newer, true, nil
	}
	if s.removed[key] {
		return nil, false, nil
	}
	s.overlay[key] = data
	return data, true, nil
}

// Put keeps the entry in this process only.
func (s *ReadOnlyStore) Put(key string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.removed, key)
	s.overlay[key] = append([]byte(nil), data...)
	return nil
}

// Remove hides the entry in this process only.
func (s *ReadOnlyStore) Remove(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.overlay, key)
	s.removed[key] = true
	return nil
}

// restamp returns the entry with fetched_at replaced and the payload bytes
// unchanged.
func restamp(raw []byte, fetchedAt time.Time) ([]byte, error) {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	stamp, err := json.Marshal(fetchedAt)
	if err != nil {
		return nil, err
	}
	env["fetched_at"] = stamp
	return json.Marshal(env)
}
