package cmd

import (
	"go/ast"
	"go/token"
	"testing"
)

// The run-level rules of football-pickups are each a single expression in
// runFootballPickups whose loss is silent: pickupRunError is table-tested in
// isolation, so replacing the final `return pickupRunError(...)` with
// `return nil` (a failed send or a lost NoBackfill archive day would record
// SUCCESS) leaves every behavioural test green (fix-wave re-review,
// 2026-09-30). These pin the glue the way connect_wiring_test.go pins the
// dispatcher order.

func TestRunFootballPickups_ReturnsTheComposedVerdictLast(t *testing.T) {
	fn := parseCmdFunc(t, "football_pickups.go", "runFootballPickups")
	stmts := fn.Body.List
	ret, ok := stmts[len(stmts)-1].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		t.Fatalf("runFootballPickups must end in a single-value return, got %T", stmts[len(stmts)-1])
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok {
		t.Fatalf("final return is %T, want a call to pickupRunError (a bare nil would record SUCCESS on a failed send or a lost archive day)", ret.Results[0])
	}
	if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "pickupRunError" {
		t.Fatalf("final return calls %v, want pickupRunError", call.Fun)
	}
	if len(call.Args) != 4 {
		t.Fatalf("pickupRunError called with %d args, want 4 (leagues, failed, sendFailed, persistErr)", len(call.Args))
	}
	if sel, ok := call.Args[2].(*ast.SelectorExpr); !ok || sel.Sel.Name != "SendFailed" {
		t.Errorf("3rd argument to pickupRunError is %T, want total.SendFailed so a failed send fails the run", call.Args[2])
	}
	if id, ok := call.Args[3].(*ast.Ident); !ok || id.Name != "persistErr" {
		t.Errorf("4th argument to pickupRunError is %T, want persistErr so a lost archive or pointer write fails the run", call.Args[3])
	}
}

// Both baseline rules (no capture, too old a capture) live in
// startFromBaseline; a run that skipped it would diff against nothing or
// against last season.
func TestRunFootballPickups_AsksStartFromBaselineBeforeDetecting(t *testing.T) {
	fn := parseCmdFunc(t, "football_pickups.go", "runFootballPickups")
	start, poll := identCallPos(fn, "startFromBaseline"), identCallPos(fn, "pollPickups")
	if start == token.NoPos || poll == token.NoPos || start > poll {
		t.Errorf("startFromBaseline at %d, pollPickups at %d: the baseline check must exist and come first", start, poll)
	}
}

// A direct sc.PlayersNFL here is the shared 24-hour copy, which makes every
// role change up to a day late and fails nothing (rosterbot-t6xk).
func TestRunFootballPickups_ReadsTheDumpThroughLoadPickupPlayers(t *testing.T) {
	fn := parseCmdFunc(t, "football_pickups.go", "runFootballPickups")
	if identCallPos(fn, "loadPickupPlayers") == token.NoPos {
		t.Error("runFootballPickups never calls loadPickupPlayers")
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "PlayersNFL" {
			t.Error("runFootballPickups reads the shared 24-hour dump directly")
		}
		return true
	})
}

// identCallPos is the position of the first direct call to name in fn.
func identCallPos(fn *ast.FuncDecl, name string) token.Pos {
	pos := token.NoPos
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && pos == token.NoPos {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
				pos = call.Pos()
			}
		}
		return true
	})
	return pos
}
