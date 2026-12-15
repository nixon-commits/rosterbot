package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// The second half of rosterbot-a4vn: low-cost settings from the 2026-11-18
// infra review, each of which is silent when it is absent.

func templateJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every bucket refuses plain HTTP. Checked over all buckets and not by name, so
// a bucket added later cannot miss it.
func TestBuckets_AllRefusePlainHTTP(t *testing.T) {
	_, raw := infraTemplate(t)
	policies := resourcesOfType(t, raw, "AWS::S3::BucketPolicy")
	buckets := resourcesOfType(t, raw, "AWS::S3::Bucket")
	if len(buckets) < 6 {
		t.Fatalf("found %d buckets, want at least the 6 known ones", len(buckets))
	}
	for id := range buckets {
		ok := false
		for _, res := range policies {
			p, _ := res["Properties"].(map[string]any)
			if templateJSON(t, p["Bucket"]) != `{"Ref":"`+id+`"}` {
				continue
			}
			doc, _ := p["PolicyDocument"].(map[string]any)
			stmts, _ := doc["Statement"].([]any)
			for _, s := range stmts {
				st, _ := s.(map[string]any)
				if st["Effect"] == "Deny" && st["Action"] == "s3:*" &&
					templateJSON(t, st["Condition"]) == `{"Bool":{"aws:SecureTransport":"false"}}` {
					ok = true
				}
			}
		}
		if !ok {
			t.Errorf("bucket %s accepts plain HTTP: no Deny on aws:SecureTransport=false", id)
		}
	}
}

// The identity table is the one store that nothing can regenerate. RETAIN
// protects it from the stack; this protects it from a person or a script.
func TestIdentityTable_HasDeletionProtection(t *testing.T) {
	_, raw := infraTemplate(t)
	tables := resourcesOfType(t, raw, "AWS::DynamoDB::GlobalTable")
	if len(tables) != 1 {
		t.Fatalf("found %d tables, want 1", len(tables))
	}
	for id, res := range tables {
		p, _ := res["Properties"].(map[string]any)
		replicas, _ := p["Replicas"].([]any)
		if len(replicas) == 0 {
			t.Fatalf("%s has no replicas", id)
		}
		for _, r := range replicas {
			rep, _ := r.(map[string]any)
			if rep["DeletionProtectionEnabled"] != true {
				t.Errorf("%s replica %v can be deleted: DeletionProtectionEnabled = %v",
					id, rep["Region"], rep["DeletionProtectionEnabled"])
			}
		}
	}
}

// Athena output expires; the run ledger does not. The operator decided both on
// 2026-12-15. Audits and season reviews read runledger/, and it holds about 2 MB,
// so a rule there would delete history and save nothing. Expiry is permanent,
// hence a pin on the set of prefixes and not only on the new rule.
func TestStateBucket_ExpiresOnlyTheAgreedLivePrefixes(t *testing.T) {
	_, raw := infraTemplate(t)
	want := map[string]float64{"athena-results/": 30, "opsalert/": 30}
	found := false
	for id, res := range resourcesOfType(t, raw, "AWS::S3::Bucket") {
		if !strings.HasPrefix(id, "StateBucket") {
			continue
		}
		found = true
		p, _ := res["Properties"].(map[string]any)
		lc, _ := p["LifecycleConfiguration"].(map[string]any)
		rules, _ := lc["Rules"].([]any)
		got := map[string]float64{}
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			if days, ok := rule["ExpirationInDays"].(float64); ok {
				prefix, _ := rule["Prefix"].(string)
				got[prefix] = days
			}
		}
		if templateJSON(t, got) != templateJSON(t, want) {
			t.Errorf("live objects expire under %v, want %v", got, want)
		}
	}
	if !found {
		t.Fatal("no StateBucket in the template")
	}
}

// A role that can pass the task roles must be able to pass them to ECS tasks
// only. The two EventBridge target roles are absent: CDK writes their policies,
// and only events.amazonaws.com can assume them.
func TestPassRole_IsLimitedToECSTasks(t *testing.T) {
	_, raw := infraTemplate(t)
	checked := map[string]bool{}
	for id, res := range resourcesOfType(t, raw, "AWS::IAM::Policy") {
		if strings.Contains(id, "EventsRole") {
			continue
		}
		p, _ := res["Properties"].(map[string]any)
		doc, _ := p["PolicyDocument"].(map[string]any)
		stmts, _ := doc["Statement"].([]any)
		for _, s := range stmts {
			st, _ := s.(map[string]any)
			if !strings.Contains(templateJSON(t, st["Action"]), "iam:PassRole") {
				continue
			}
			checked[id] = true
			if !strings.Contains(templateJSON(t, st["Condition"]), `"iam:PassedToService":"ecs-tasks.amazonaws.com"`) {
				t.Errorf("%s passes roles to any service: %s", id, templateJSON(t, st))
			}
		}
	}
	for _, prefix := range []string{"LineupApi", "Dispatch", "Build"} {
		ok := false
		for id := range checked {
			ok = ok || strings.HasPrefix(id, prefix)
		}
		if !ok {
			t.Errorf("no PassRole statement found on the %s role; this pin sees nothing there", prefix)
		}
	}
}

// CodeBuild creates its own log group with no expiry when the project names
// none. Every log group in the template must state a retention, and the project
// must use one of them.
func TestLogGroups_AllHaveARetention(t *testing.T) {
	_, raw := infraTemplate(t)
	groups := resourcesOfType(t, raw, "AWS::Logs::LogGroup")
	for id, res := range groups {
		p, _ := res["Properties"].(map[string]any)
		if p["RetentionInDays"] == nil {
			t.Errorf("log group %s never expires", id)
		}
	}
	projects := resourcesOfType(t, raw, "AWS::CodeBuild::Project")
	if len(projects) != 1 {
		t.Fatalf("found %d CodeBuild projects, want 1", len(projects))
	}
	for _, res := range projects {
		p, _ := res["Properties"].(map[string]any)
		logs := templateJSON(t, p["LogsConfig"])
		ok := false
		for id := range groups {
			ok = ok || strings.Contains(logs, `{"Ref":"`+id+`"}`)
		}
		if !ok {
			t.Errorf("the CodeBuild project logs to a group this stack does not own: LogsConfig = %s", logs)
		}
	}
}
