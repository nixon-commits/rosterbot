package cache

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// sealedStore fails the test on any write, so a test over it proves that the
// base of a ReadOnlyStore is never changed.
type sealedStore struct {
	Store
	t *testing.T
}

func (s sealedStore) Put(key string, _ []byte) error {
	s.t.Errorf("Put(%q) reached the base store", key)
	return nil
}

func (s sealedStore) Remove(key string) error {
	s.t.Errorf("Remove(%q) reached the base store", key)
	return nil
}

func seeded(t *testing.T, key, value string, age time.Duration) sealedStore {
	t.Helper()
	base := NewMemStore()
	c := NewWithStore[string](base, time.Hour)
	if _, err := c.Get(key, func() (string, error) { return value, nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := SetFetchedAt(base, key, time.Now().Add(-age)); err != nil || !ok {
		t.Fatalf("SetFetchedAt = %v, %v", ok, err)
	}
	return sealedStore{base, t}
}

func TestReadOnlyStore_WritesStayInTheProcess(t *testing.T) {
	base := seeded(t, "k", "old", 0)
	ro := NewReadOnlyStore(base, nil)

	if err := ro.Put("k", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := ro.Get("k"); !ok || string(got) != "new" {
		t.Errorf("Get after Put = %q, %v, want the new value", got, ok)
	}
	if err := ro.Remove("k"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ro.Get("k"); ok {
		t.Error("Get after Remove still finds the entry")
	}
	if raw, ok, _ := base.Get("k"); !ok || !strings.Contains(string(raw), "old") {
		t.Errorf("base entry = %q, %v, want it unchanged", raw, ok)
	}
}

// An expired entry is served only for the keys that anyAge names. For the
// others the cache fetches, and the result must not reach the base.
func TestReadOnlyStore_AnyAgeIsPerKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		anyAge func(string) bool
		want   string
	}{
		{"named key", func(k string) bool { return k == "k" }, "stored"},
		{"other key", func(k string) bool { return k != "k" }, "fetched"},
		{"no rule", nil, "fetched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ro := NewReadOnlyStore(seeded(t, "k", "stored", 48*time.Hour), tc.anyAge)
			c := NewWithStore[string](ro, time.Hour)
			got, err := c.Get("k", func() (string, error) { return "fetched", nil })
			if err != nil || got != tc.want {
				t.Errorf("Get = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

type brokenStore struct{ Store }

func (brokenStore) Get(string) ([]byte, bool, error) { return nil, false, errors.New("denied") }

// A read failure is not a miss. If it read as one, a missing permission would
// look like a season with no data.
func TestReadOnlyStore_ReadErrorIsNotAMiss(t *testing.T) {
	if _, _, err := NewReadOnlyStore(brokenStore{NewMemStore()}, nil).Get("k"); err == nil {
		t.Error("Get hid the error of the base store")
	}
}
