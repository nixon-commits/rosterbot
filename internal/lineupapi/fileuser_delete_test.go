package lineupapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A delete that fails after it removed the profile must not keep the claims:
// the profile is the only record that names them (rosterbot-8yov). A read-only
// users directory makes os.RemoveAll empty alice's directory and then fail to
// remove the directory itself.
func TestFileDeleteUser_RetryAfterAFailureFreesTheClaims(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	ctx := context.Background()
	dir := t.TempDir()
	s := NewFileUserStore(dir)
	gone := &User{ID: "gone", Email: "gone@example.test", TeamID: "team-9", Role: RoleMember, Status: UserActive}
	if err := s.CreateUser(ctx, gone); err != nil {
		t.Fatal(err)
	}
	users := filepath.Join(dir, "users")
	if err := os.Chmod(users, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(users, 0o755) })
	if err := s.DeleteUser(ctx, "gone"); err == nil {
		t.Fatal("DeleteUser succeeded; this test proves nothing without the failure")
	}
	if err := os.Chmod(users, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, "gone"); err != nil {
		t.Fatalf("second DeleteUser: %v", err)
	}
	next := &User{ID: "next", Email: gone.Email, TeamID: gone.TeamID, Role: RoleMember, Status: UserActive}
	if err := s.CreateUser(ctx, next); err != nil {
		t.Fatalf("a new user with the deleted user's email and team = %v, want nil", err)
	}
}
