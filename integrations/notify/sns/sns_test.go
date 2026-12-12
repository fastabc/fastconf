package sns

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// Shapes follow the AWS notification examples linked in match.go and the cloud
// notification cookbook; all identifiers and content are synthetic.
const native = `{"Records":[{"eventSource":"aws:s3","eventName":"ObjectCreated:Put","s3":{"bucket":{"name":"b"},"object":{"key":"app+%2B.json"}}}]}`
const bridge = `{"source":"aws.s3","detail-type":"Object Created","detail":{"bucket":{"name":"b"},"object":{"key":"app +.json"}}}`

func TestNotificationFormats(t *testing.T) {
	wrapped, _ := json.Marshal(map[string]string{"Type": "Notification", "TopicArn": "topic", "Message": native})
	cfg := Config{Source: S3, Bucket: "b", Key: "app +.json", TopicARN: "topic"}
	for _, tc := range []struct {
		name, body       string
		matched, invalid bool
	}{
		{"native", native, true, false},
		{"eventbridge", bridge, true, false},
		{"sns-envelope", string(wrapped), true, false},
		{"other-bucket", strings.ReplaceAll(native, `"b"`, `"other"`), false, false},
		{"other-topic", strings.ReplaceAll(string(wrapped), `"topic"`, `"other"`), false, false},
		{"s3-test-event", `{"Service":"Amazon S3","Event":"s3:TestEvent"}`, false, false},
		{"malformed", "not json", false, true},
		{"null", "null", false, true},
		{"missing-identity", `{}`, false, true},
		{"incomplete-eventbridge", `{"source":"aws.s3"}`, false, true},
		{"empty-key", strings.ReplaceAll(native, "app+%2B.json", ""), false, true},
		{"invalid-escape", strings.ReplaceAll(native, "app+%2B.json", "%zz"), false, true},
		{"oversized", strings.Repeat("x", (1<<20)+1), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matched, err := match(cfg, tc.body)
			if matched != tc.matched || (err != nil) != tc.invalid {
				t.Fatalf("match=%t, err=%v; want matched=%t, invalid=%t", matched, err, tc.matched, tc.invalid)
			}
		})
	}
	ssm := Config{Source: ParameterStore, Path: "/app"}
	for name, want := range map[string]bool{"/app/key": true, "/application/key": false} {
		body := `{"source":"aws.ssm","detail-type":"Parameter Store Change","detail":{"name":"` + name + `","operation":"Update"}}`
		if ok, err := match(ssm, body); ok != want || err != nil {
			t.Fatalf("path %s = %t, %v", name, ok, err)
		}
	}
	app := Config{Source: AppConfig, Application: "a", Environment: "e", Profile: "p"}
	for _, event := range []string{"OnDeploymentStart", "OnDeploymentComplete", "OnDeploymentRolledBack"} {
		body := `{"Type":"` + event + `","Application":{"Id":"a"},"Environment":{"Id":"e"},"ConfigurationProfile":{"Id":"p"}}`
		if ok, err := match(app, body); !ok || err != nil {
			t.Fatalf("deployment %s = %t, %v", event, ok, err)
		}
	}
}

type fakeQueue struct {
	messages chan string
	ack      chan struct{}
	failAck  bool
	ackError error
}

func (q *fakeQueue) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	select {
	case body := <-q.messages:
		return &sqs.ReceiveMessageOutput{Messages: []types.Message{{Body: &body, ReceiptHandle: aws.String("receipt")}}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (q *fakeQueue) DeleteMessageBatch(context.Context, *sqs.DeleteMessageBatchInput, ...func(*sqs.Options)) (*sqs.DeleteMessageBatchOutput, error) {
	if q.ackError != nil {
		return nil, q.ackError
	}
	if q.failAck {
		return &sqs.DeleteMessageBatchOutput{Failed: []types.BatchResultErrorEntry{{Id: aws.String("0")}}}, nil
	}
	q.ack <- struct{}{}
	return &sqs.DeleteMessageBatchOutput{}, nil
}

func TestAckWaitsForRefreshAndReportsPartialFailure(t *testing.T) {
	for _, failure := range []string{"", "partial", "transport"} {
		q := &fakeQueue{messages: make(chan string, 1), ack: make(chan struct{}, 1), failAck: failure == "partial"}
		if failure == "transport" {
			q.ackError = errors.New("url?token=secret")
		}
		reported := make(chan error, 1)
		c, err := New(Config{QueueURL: "q", Source: S3, Bucket: "b", Key: "app +.json", OnError: func(e error) { reported <- e }}, q)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		started, finish, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			defer close(done)
			done <- c.Run(ctx, func(ctx context.Context) error {
				close(started)
				select {
				case <-finish:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		}()
		t.Cleanup(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("consumer did not stop after cancellation")
			}
		})
		q.messages <- native
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("refresh did not start")
		}
		select {
		case <-q.ack:
			t.Fatal("ack before refresh")
		default:
		}
		close(finish)
		if failure != "" {
			select {
			case err := <-reported:
				if strings.Contains(err.Error(), "secret") {
					t.Fatal("leaked SDK error")
				}
				if q.ackError != nil && !errors.Is(err, q.ackError) {
					t.Fatal("lost SDK error cause")
				}
			case <-ctx.Done():
				t.Fatal("missing partial failure")
			}
		} else {
			select {
			case <-q.ack:
			case <-ctx.Done():
				t.Fatal("missing ack")
			}
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown: %v", err)
		}
	}
}

func awaitSignal[T any](t *testing.T, ctx context.Context, ch <-chan T, what string) T {
	t.Helper()
	select {
	case event := <-ch:
		return event
	case <-ctx.Done():
		t.Fatalf("timeout waiting for %s: %v", what, ctx.Err())
		var zero T
		return zero
	}
}

func TestConsumerRecoversFromRedelivery(t *testing.T) {
	testRedelivery(t, false)
}

func TestConsumer_OnErrorPanicRecovered(t *testing.T) {
	testRedelivery(t, true)
}

func testRedelivery(t *testing.T, panicOnError bool) {
	t.Helper()
	q := &fakeQueue{messages: make(chan string, 1), ack: make(chan struct{}, 1)}
	reported := make(chan error, 1)
	c, err := New(Config{QueueURL: "q", Source: S3, Bucket: "b", Key: "app +.json", OnError: func(e error) {
		reported <- e
		if panicOnError {
			panic("callback failed")
		}
	}}, q)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name() != "sns" {
		t.Fatalf("Name = %q", c.Name())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var calls, published atomic.Int32
	refreshErr := errors.New("temporary failure")
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx, func(context.Context) error {
			if calls.Add(1) == 1 {
				return refreshErr
			}
			// Model an idempotent refresh without importing the Manager.
			published.CompareAndSwap(0, 1)
			return nil
		})
	}()

	q.messages <- bridge
	if err := awaitSignal(t, ctx, reported, "refresh failure"); !errors.Is(err, refreshErr) {
		t.Fatalf("refresh error = %v", err)
	}
	select {
	case <-q.ack:
		t.Fatal("failed refresh was acknowledged")
	default:
	}
	if published.Load() != 0 {
		t.Fatal("failed refresh advanced state")
	}

	q.messages <- bridge
	awaitSignal(t, ctx, q.ack, "redelivery acknowledgement")
	if published.Load() != 1 {
		t.Fatal("redelivery did not publish")
	}
	q.messages <- bridge
	awaitSignal(t, ctx, q.ack, "duplicate acknowledgement")
	if calls.Load() != 3 || published.Load() != 1 {
		t.Fatal("duplicate was not refreshed idempotently")
	}
	cancel()
	wait, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := awaitSignal(t, wait, done, "consumer shutdown"); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestIndependentQueuesUpdateBothReplicas(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var source atomic.Int32
	var replicas [2]atomic.Int32
	var queues [2]*fakeQueue
	done := make(chan error, len(queues))
	for i := range queues {
		q := &fakeQueue{messages: make(chan string, 1), ack: make(chan struct{}, 1)}
		queues[i] = q
		c, err := New(Config{QueueURL: "dedicated", Source: S3, Bucket: "b", Key: "app +.json"}, q)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			done <- c.Run(ctx, func(context.Context) error {
				replicas[i].Store(source.Load())
				return nil
			})
		}()
	}
	source.Store(2)
	queues[0].messages <- native
	awaitSignal(t, ctx, queues[0].ack, "first acknowledgement")
	if replicas[0].Load() != 2 || replicas[1].Load() != 0 {
		t.Fatal("first queue did not update only its replica")
	}
	queues[1].messages <- native
	awaitSignal(t, ctx, queues[1].ack, "second acknowledgement")
	if replicas[1].Load() != 2 {
		t.Fatal("second replica did not converge")
	}
	cancel()
	wait, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	for range queues {
		if err := awaitSignal(t, wait, done, "consumer shutdown"); !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown: %v", err)
		}
	}
}

type deadlineQueue struct {
	stop      context.CancelFunc
	deadlines chan [2]time.Time
	expires   time.Time
}

func (q *deadlineQueue) ReceiveMessage(_ context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	q.expires = time.Now().Add(time.Duration(in.VisibilityTimeout) * time.Second)
	return &sqs.ReceiveMessageOutput{Messages: []types.Message{{Body: aws.String(native), ReceiptHandle: aws.String("local")}}}, nil
}

func (q *deadlineQueue) DeleteMessageBatch(ctx context.Context, _ *sqs.DeleteMessageBatchInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageBatchOutput, error) {
	deadline, _ := ctx.Deadline()
	q.deadlines <- [2]time.Time{deadline, q.expires}
	q.stop()
	return &sqs.DeleteMessageBatchOutput{}, nil
}

func TestAckHasIndependentBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// Use a separate unbounded parent so its deadline cannot conceal an
	// oversized acknowledgement budget supplied by the consumer.
	runCtx, stop := context.WithCancel(context.Background())
	defer stop()
	q := &deadlineQueue{stop: stop, deadlines: make(chan [2]time.Time, 1)}
	c, err := New(Config{QueueURL: "q", Source: S3, Bucket: "b", Key: "app +.json"}, q)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Run(runCtx, func(context.Context) error { return nil }) }()

	select {
	case deadlines := <-q.deadlines:
		remaining := time.Until(deadlines[0])
		if remaining <= 0 || remaining > 5*time.Second {
			t.Fatalf("ACK budget = %v, want at most 5s", remaining)
		}
		if !deadlines[0].Before(deadlines[1]) {
			t.Fatal("ACK deadline exceeds visibility")
		}
	case <-ctx.Done():
		t.Fatal("message was not acknowledged")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
