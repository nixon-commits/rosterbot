package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// propertiesOfType returns the Properties of every resource of one
// CloudFormation type, keyed by logical id.
func propertiesOfType(t *testing.T, typ string) map[string]map[string]any {
	t.Helper()
	_, raw := infraTemplate(t)
	out := map[string]map[string]any{}
	for id, res := range resourcesOfType(t, raw, typ) {
		p, _ := res["Properties"].(map[string]any)
		out[id] = p
	}
	return out
}

// functionID returns the logical id of the one Lambda whose environment carries
// has and does not carry hasNot (which may be empty).
func functionID(t *testing.T, has, hasNot string) string {
	t.Helper()
	var ids []string
	for id, p := range propertiesOfType(t, "AWS::Lambda::Function") {
		env, _ := p["Environment"].(map[string]any)
		vars, _ := env["Variables"].(map[string]any)
		_, want := vars[has]
		_, reject := vars[hasNot]
		if want && !reject {
			ids = append(ids, id)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("%d functions carry %s without %q, want exactly 1: %v", len(ids), has, hasNot, ids)
	}
	return ids[0]
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// asyncFailureFunctions are the two Lambdas that EventBridge invokes
// asynchronously. Dispatch shares IDENTITY_TABLE with the API Lambda, which is
// invoked synchronously and is told apart by its token parameter.
func asyncFailureFunctions(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"OpsNotify": functionID(t, "JOB_SCHEDULES", ""),
		"Dispatch":  functionID(t, "IDENTITY_TABLE", "API_TOKEN_PARAM"),
	}
}

// An event that fails all its attempts must land in a queue, not vanish. Lambda
// tries an async event three times in about three minutes and then drops it, so
// a short Pushover outage used to lose a job-failure alert with no trace.
func TestAsyncFailure_BothFunctionsKeepTheFailedEvent(t *testing.T) {
	queues := propertiesOfType(t, "AWS::SQS::Queue")
	configs := propertiesOfType(t, "AWS::Lambda::EventInvokeConfig")
	seen := map[string]string{}
	for name, fnID := range asyncFailureFunctions(t) {
		dest := ""
		for _, p := range configs {
			if !strings.Contains(asJSON(t, p["FunctionName"]), `"`+fnID+`"`) {
				continue
			}
			for qID := range queues {
				if strings.Contains(asJSON(t, p["DestinationConfig"]), `"OnFailure"`) &&
					strings.Contains(asJSON(t, p["DestinationConfig"]), `"`+qID+`"`) {
					dest = qID
				}
			}
		}
		if dest == "" {
			t.Errorf("%s has no SQS on-failure destination", name)
			continue
		}
		if prev, dup := seen[dest]; dup {
			t.Errorf("%s and %s share queue %s; one queue each keeps a failure attributable", name, prev, dest)
		}
		seen[dest] = name
		if got := queues[dest]["MessageRetentionPeriod"]; got != float64(14*24*60*60) {
			t.Errorf("%s queue keeps messages for %v s, want the SQS maximum of 14 days", name, got)
		}
	}
}

// The alarm reads Lambda's own drop counter, not the depth of the queue. A
// depth alarm stays in ALARM until someone empties the queue, and CloudWatch
// notifies on a transition only, so every later failure would be silent.
func TestAsyncFailure_EachFunctionHasADropAlarmThatEmailsTheOperator(t *testing.T) {
	topics := propertiesOfType(t, "AWS::SNS::Topic")
	if len(topics) != 1 {
		t.Fatalf("template holds %d SNS topics, want 1", len(topics))
	}
	var topicID string
	for id := range topics {
		topicID = id
	}
	for name, fnID := range asyncFailureFunctions(t) {
		n := 0
		for _, p := range propertiesOfType(t, "AWS::CloudWatch::Alarm") {
			if p["MetricName"] != "AsyncEventsDropped" ||
				!strings.Contains(asJSON(t, p["Dimensions"]), `"`+fnID+`"`) {
				continue
			}
			n++
			if p["Namespace"] != "AWS/Lambda" || p["Statistic"] != "Sum" ||
				p["Threshold"] != float64(0) || p["ComparisonOperator"] != "GreaterThanThreshold" {
				t.Errorf("%s alarm does not fire on the first dropped event: %s", name, asJSON(t, p))
			}
			if p["TreatMissingData"] != "notBreaching" {
				t.Errorf("%s alarm treats missing data as %v, want notBreaching", name, p["TreatMissingData"])
			}
			if want := `[{"Ref":"` + topicID + `"}]`; asJSON(t, p["AlarmActions"]) != want {
				t.Errorf("%s alarm actions = %s, want %s", name, asJSON(t, p["AlarmActions"]), want)
			}
		}
		if n != 1 {
			t.Errorf("%s has %d AsyncEventsDropped alarms, want 1", name, n)
		}
	}
}

// The alarm must not depend on the Lambda that failed. CisAlarmRule sends
// alarms to OpsNotify, so a drop alarm named in any rule would be reported by
// the function it reports on. The topic must not reach a Lambda either.
func TestAsyncFailure_TheAlertPathUsesNoLambda(t *testing.T) {
	rules := asJSON(t, propertiesOfType(t, "AWS::Events::Rule"))
	n := 0
	for _, p := range propertiesOfType(t, "AWS::CloudWatch::Alarm") {
		if p["MetricName"] != "AsyncEventsDropped" {
			continue
		}
		n++
		name, _ := p["AlarmName"].(string)
		if name == "" {
			t.Errorf("drop alarm has no explicit name: %s", asJSON(t, p))
			continue
		}
		if strings.HasPrefix(name, cisAlarmPrefix) || strings.Contains(rules, name) {
			t.Errorf("alarm %s is routed to EventBridge, and so to OpsNotify", name)
		}
	}
	if n == 0 {
		t.Fatal("no drop alarm in the template; this test checked nothing")
	}
	for id, p := range propertiesOfType(t, "AWS::SNS::Subscription") {
		if p["Protocol"] == "lambda" {
			t.Errorf("subscription %s sends the alarm to a Lambda", id)
		}
	}
}

// A topic with a custom policy loses the default one, and with it the right of
// CloudWatch to publish. The alarm would then change state and tell nobody.
func TestAsyncFailure_TopicKeepsItsDefaultPolicy(t *testing.T) {
	if p := propertiesOfType(t, "AWS::SNS::TopicPolicy"); len(p) != 0 {
		t.Errorf("a topic policy replaces the default that lets CloudWatch publish: %s", asJSON(t, p))
	}
	for id, p := range propertiesOfType(t, "AWS::SNS::Topic") {
		if k, ok := p["KmsMasterKeyId"]; ok {
			t.Errorf("topic %s uses KMS key %v; CloudWatch cannot publish through the AWS managed key", id, k)
		}
	}
}
