package lineupapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The local lister must agree with the S3 one about another league.
func TestFileInfraIgnoresAnotherLeague(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{".pool/pool-available.json", ".pool/league=lg2/pool-available.json"} {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := NewFileInfraStore(root).ListPrefix(context.Background(), "pool/")
	if err != nil {
		t.Fatal(err)
	}
	if got.Objects != 1 {
		t.Errorf("Objects = %d, want 1 (the original league only)", got.Objects)
	}
}
