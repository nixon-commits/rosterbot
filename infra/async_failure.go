package main

import (
	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awscloudwatch"
	"github.com/aws/aws-cdk-go/awscdk/v2/awscloudwatchactions"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslambda"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslambdadestinations"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssns"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssqs"
	"github.com/aws/constructs-go/constructs/v10"
	"github.com/aws/jsii-runtime-go"
)

// The failure path for the two Lambdas that EventBridge invokes asynchronously
// (rosterbot-a4vn).
//
// Lambda tries an async event three times in about three minutes and then drops
// it. For OpsNotify, a Pushover outage longer than that lost the alert: Streak
// speaks on the first and the third consecutive failure only, so a daily job
// stayed silent until its third failure. For Dispatch, a dropped event is a job
// that never started for any tenant, which the heartbeat reports hours later.
//
// Two things happen now. The event goes to a queue, where the operator can read
// it and send it again. An alarm emails the operator through SNS. Email and not
// Pushover, because the alarm reports that the Pushover path failed, and not
// through OpsNotify, because a function cannot report its own failure.

// opsAlarmPrefix names these alarms. It must differ from cisAlarmPrefix:
// CisAlarmRule matches alarms by name and delivers them to OpsNotify.
const opsAlarmPrefix = "rosterbot-ops-"

// asyncFunction is one Lambda to protect. consequence completes the sentence
// "this alarm means that ..." for the reader of the email.
type asyncFunction struct {
	name        string
	fn          awslambda.Function
	consequence string
}

// addAsyncFailurePath gives each function a failure queue and an alarm, and
// creates the one topic the alarms publish to.
//
// The topic has no subscription in the template. An email subscription holds an
// address, which does not belong in git, and SNS needs a person to confirm it in
// any case. docs/ops-alerting.md has the command. CloudFormation never removes a
// subscription it did not create, so later deploys leave it alone.
func addAsyncFailurePath(scope constructs.Construct, fns []asyncFunction) {
	// No EnforceSSL and no AddToResourcePolicy here. Either one creates a topic
	// policy that REPLACES the default, and the default is what lets CloudWatch
	// alarms in this account publish. No MasterKey either: CloudWatch cannot
	// use the AWS managed SNS key. Both mistakes deploy green and silence the
	// alarm, so TestAsyncFailure_TopicKeepsItsDefaultPolicy pins them.
	topic := awssns.NewTopic(scope, jsii.String("OpsAlarmTopic"), &awssns.TopicProps{
		DisplayName: jsii.String("Rosterbot ops alarms"),
	})
	awscdk.NewCfnOutput(scope, jsii.String("OpsAlarmTopicArn"), &awscdk.CfnOutputProps{Value: topic.TopicArn()})

	for _, f := range fns {
		// One queue for each function, so a message needs no decoding to know
		// which one failed. 14 days is the SQS maximum.
		queue := awssqs.NewQueue(scope, jsii.String(f.name+"FailedEvents"), &awssqs.QueueProps{
			RetentionPeriod: awscdk.Duration_Days(jsii.Number(14)),
			EnforceSSL:      jsii.Bool(true),
		})
		awscdk.NewCfnOutput(scope, jsii.String(f.name+"FailedEventsUrl"), &awscdk.CfnOutputProps{Value: queue.QueueUrl()})
		// RetryAttempts and MaxEventAge stay unset: the defaults (2 retries,
		// 6 hours) are already the maximums.
		f.fn.ConfigureAsyncInvoke(&awslambda.EventInvokeConfigOptions{
			OnFailure: awslambdadestinations.NewSqsDestination(queue),
		})

		// AsyncEventsDropped and not the queue depth. A depth alarm stays in
		// ALARM until someone empties the queue, and CloudWatch notifies on a
		// transition only, so each later failure would be silent. This counter
		// returns to zero by itself. It also counts an event that Lambda could
		// not deliver to the queue. Not Errors, which counts each attempt and
		// so would email about a failure that the retry repaired.
		alarm := f.fn.Metric(jsii.String("AsyncEventsDropped"), &awscloudwatch.MetricOptions{
			Statistic: jsii.String("Sum"),
			Period:    awscdk.Duration_Minutes(jsii.Number(5)),
		}).CreateAlarm(scope, jsii.String(f.name+"DroppedEventAlarm"), &awscloudwatch.CreateAlarmOptions{
			AlarmName: jsii.String(opsAlarmPrefix + f.name + "-dropped-event"),
			AlarmDescription: jsii.String(f.name + " failed all attempts on an event, so " + f.consequence +
				". The event is in the " + f.name + "FailedEvents queue. See docs/ops-alerting.md."),
			Threshold:          jsii.Number(0),
			EvaluationPeriods:  jsii.Number(1),
			ComparisonOperator: awscloudwatch.ComparisonOperator_GREATER_THAN_THRESHOLD,
			TreatMissingData:   awscloudwatch.TreatMissingData_NOT_BREACHING,
		})
		alarm.AddAlarmAction(awscloudwatchactions.NewSnsAction(topic))
	}
}
