package s3lineup

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/s3blob/s3blobtest"
)

// The page judges the original league. Another league's objects are under the
// same prefix, and a fresh one must not hide a job that stopped.
func TestInfraListPrefixIgnoresAnotherLeague(t *testing.T) {
	old := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	f := s3blobtest.With(map[string][]byte{
		"analysis/grades/user=u1/dt=2026-07-01/system=atc-ros/grades.ndjson":              []byte("a"),
		"analysis/grades/league=lg2/user=u1/dt=2026-07-02/system=other-ros/grades.ndjson": []byte("bb"),
	})
	f.Modified["analysis/grades/user=u1/dt=2026-07-01/system=atc-ros/grades.ndjson"] = old
	f.Modified["analysis/grades/league=lg2/user=u1/dt=2026-07-02/system=other-ros/grades.ndjson"] = old.Add(48 * time.Hour)

	got, err := (&InfraStore{blob: f.Blob("b", "")}).ListPrefix(context.Background(), "analysis/grades/")
	if err != nil {
		t.Fatal(err)
	}
	if got.Objects != 1 || got.Bytes != 1 || !got.LastModified.Equal(old) ||
		fmt.Sprint(got.Partitions) != "[2026-07-01]" || fmt.Sprint(got.Subkeys) != "[atc-ros]" || len(got.Tenants) != 1 {
		t.Errorf("another league entered the listing: %+v", got)
	}
}
