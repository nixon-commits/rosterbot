package main

import (
	"context"
	"reflect"
	"testing"

	"github.com/nixon-commits/rosterbot/internal/lineupapi"
)

// nonStoreFields are the lineupapi.Config fields that buildStores deliberately
// does NOT set, because main owns them: they come from SSM, from ECS, or from
// the WebAuthn RP config rather than from the state bucket.
//
// This is an allowlist rather than a denylist on purpose. A new *store* field
// added to Config fails TestBuildStores_WiresEveryStoreField immediately, which
// is the point. A new non-store field fails it too, and the author has to come
// here and say so explicitly — a deliberate act, rather than a silent default
// that lets the next field go unwired the way Trades and TradeValues did.
var nonStoreFields = map[string]string{
	"Token":         "bearer token, from SSM",
	"Jobs":          "ECS runner, needs an AWS SDK client",
	"WebAuthn":      "RP config, built from SSM-published RP_ID/RP_ORIGIN",
	"SessionSecret": "HMAC secret, from SSM",
	// Owned by main, not buildStores, and deliberately so: it resolves stores
	// PER CALLER, so it cannot be built from the single tenant buildStores
	// composes its flat fields from. Those flat fields remain the fallback
	// shape for `rosterbot serve` and the tests; this provider is what answers
	// a real request.
	"Tenants":       "per-caller store provider, built in main from the state bucket",
	"Leagues":       "the same provider as Tenants, set beside it in main",
	"DefaultTenant": "the bearer caller's stand-in user id, set in main from ROSTERBOT_USER_ID",
	"DefaultTeamID": "serve-only FANTRAX_TEAM_ID fallback; the Lambda resolves the team through DefaultTenant",
	// Not a store and not nilable: an int limit. Zero is the wired value on
	// purpose, because signup.go reads zero as defaultSignupMaxUnproven and no
	// deployment overrides it.
	"SignupMaxUnproven": "POST /v1/signup abuse limit; zero selects the default in signup.go",
}

// TestBuildStores_WiresEveryStoreField is the regression guard for the class of
// bug rosterbot-gi2 was: Trades and TradeValues were declared on Config, routed
// in handler.go, and granted IAM in infra.go, but never assigned in the Lambda's
// Config literal. handleTrades/handleTradeValues return 501 "not configured" on
// a nil store, so GET /v1/trades and /v1/trades/values answered 501 in
// production from the day the Trades tab shipped — and nothing anywhere failed.
// cmd/serve.go DID wire them, so local development looked perfectly healthy.
//
// A test naming Trades and TradeValues specifically would only pin the bug we
// already found. Reflecting over the struct pins the bug we have not found yet:
// the next store field someone adds to Config and forgets here.
func TestBuildStores_WiresEveryStoreField(t *testing.T) {
	// LoadDefaultConfig reads the ambient AWS environment. Pin a region so the
	// result does not depend on the developer's or CI's config, and so a
	// missing region can never turn this guard into a silent skip.
	t.Setenv("AWS_REGION", "us-west-1")
	// buildStores refuses to start without a tenant directory: a session names
	// a user, and with nowhere to resolve it the Lambda would reject every
	// passkey login. Failing at construction is louder than failing per-request.
	t.Setenv("IDENTITY_TABLE", "test-identity-table")
	// Set for the same reason as AWS_REGION above: buildStores wires the Sealer
	// only when this is non-empty, and infra.go always sets it in production.
	// Leaving it unset made the guard report Sealer as unwired on every run — a
	// false positive about a field that is fine, which is how a guard gets
	// ignored rather than read.
	t.Setenv("FANTRAX_CRED_KEY", "arn:aws:kms:us-west-1:111122223333:key/test")

	cfg, err := buildStores(context.Background(), "test-bucket")
	if err != nil {
		t.Fatalf("buildStores: %v", err)
	}

	v := reflect.ValueOf(cfg)
	typ := v.Type()
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		if reason, ok := nonStoreFields[name]; ok {
			t.Logf("skipping %s (%s)", name, reason)
			continue
		}
		f := v.Field(i)
		switch f.Kind() {
		case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func:
			if f.IsNil() {
				t.Errorf("lineupapi.Config.%s is nil after buildStores — every route "+
					"backed by it will answer 501 %q in production. Wire it in "+
					"buildStores, or add it to nonStoreFields with a reason if main "+
					"owns it.", name, "not configured")
			}
		default:
			t.Errorf("lineupapi.Config.%s has unexpected kind %s; this guard only "+
				"understands nilable fields. Add it to nonStoreFields or extend "+
				"the switch.", name, f.Kind())
		}
	}
}

// TestBuildStores_TradesAndTradeValuesAreDistinct pins the specific thing the
// reflective guard above cannot see: that the two Trades artifacts read from
// two different prefixes. layout.go keeps them separate deliberately — they
// have different producers (Lineup hourly vs TeamValues daily) and different
// cadences, and one prefix would judge both by whichever object is newest,
// hiding a dead daily producer behind a healthy hourly one. Wiring both to the
// same store would satisfy the nil check and silently reintroduce exactly that.
func TestBuildStores_TradesAndTradeValuesAreDistinct(t *testing.T) {
	t.Setenv("AWS_REGION", "us-west-1")
	// buildStores refuses to start without a tenant directory: a session names
	// a user, and with nowhere to resolve it the Lambda would reject every
	// passkey login. Failing at construction is louder than failing per-request.
	t.Setenv("IDENTITY_TABLE", "test-identity-table")
	// Set for the same reason as AWS_REGION above: buildStores wires the Sealer
	// only when this is non-empty, and infra.go always sets it in production.
	// Leaving it unset made the guard report Sealer as unwired on every run — a
	// false positive about a field that is fine, which is how a guard gets
	// ignored rather than read.
	t.Setenv("FANTRAX_CRED_KEY", "arn:aws:kms:us-west-1:111122223333:key/test")

	cfg, err := buildStores(context.Background(), "test-bucket")
	if err != nil {
		t.Fatalf("buildStores: %v", err)
	}
	if cfg.Trades == (lineupapi.ObjectStore)(nil) || cfg.TradeValues == (lineupapi.ObjectStore)(nil) {
		t.Fatal("Trades and TradeValues must both be wired")
	}
	if reflect.ValueOf(cfg.Trades).Pointer() == reflect.ValueOf(cfg.TradeValues).Pointer() {
		t.Error("Trades and TradeValues point at the same store; they must read " +
			"from separate prefixes (layout.Trades vs layout.TradeValues)")
	}
}
