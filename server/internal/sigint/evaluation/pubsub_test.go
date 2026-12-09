package evaluation

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/pubsub/v2/pstest"
	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	"github.com/speakeasy-api/gram/infra/gen"
	conversationv1 "github.com/speakeasy-api/gram/infra/gen/gram/conversation/v1"
	sigintv1 "github.com/speakeasy-api/gram/infra/gen/gram/sigint/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/classifier/classifiertest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// pubsubHarness runs the evaluation subscription against an in-process Pub/Sub
// server and collects readings in a test-only subscription.
type pubsubHarness struct {
	client *pubsub.Client
	input  gcp.Publisher[*conversationv1.MessageEvent]
	output gcp.Publisher[*sigintv1.Reading]
	sub    gcp.Subscriber[*conversationv1.MessageEvent]
	sink   string
}

func newPubSubHarness(t *testing.T) (context.Context, *pubsubHarness) {
	t.Helper()
	// Own the transport so the test works without a separately running emulator
	// and cannot accidentally use the developer's or CI's Pub/Sub endpoint.
	server := pstest.NewServer()
	t.Cleanup(func() { require.NoError(t, server.Close()) })

	conn, err := grpc.NewClient(server.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	project := "sigint-test-" + uuid.NewString()

	client, err := pubsub.NewClient(ctx, project, option.WithGRPCConn(conn))
	if err != nil {
		require.NoError(t, conn.Close())
	}
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	broker := gcp.NewEmulatedPubSub(testenv.NewLogger(t), project, client, gen.Descriptors)

	inputPub, err := gcp.PubSubPublisherForMessage(ctx, broker, &conversationv1.MessageEvent{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, inputPub.Stop(context.Background())) })

	outputPub, err := gcp.PubSubPublisherForMessage(ctx, broker, &sigintv1.Reading{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, outputPub.Stop(context.Background())) })

	sub, err := gcp.PubSubSubscriberForMessage(ctx, broker, &conversationv1.MessageEvent{}, &sigintv1.Evaluator{})
	require.NoError(t, err)

	// A test-only sink receives readings without adding a production storage consumer.
	var sink pubsubpb.Subscription
	sink.Name = "projects/" + project + "/subscriptions/readings-test"
	sink.Topic = "projects/" + project + "/topics/gram-sigint-v1-reading"

	_, err = client.SubscriptionAdminClient.CreateSubscription(ctx, &sink)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, name := range []string{"readings-test", "gram-sigint-v1-evaluator"} {
			require.NoError(t, client.SubscriptionAdminClient.DeleteSubscription(cleanup, &pubsubpb.DeleteSubscriptionRequest{Subscription: "projects/" + project + "/subscriptions/" + name}))
		}
		for _, name := range []string{"gram-sigint-v1-reading", "gram-conversation-v1-message-event"} {
			require.NoError(t, client.TopicAdminClient.DeleteTopic(cleanup, &pubsubpb.DeleteTopicRequest{Topic: "projects/" + project + "/topics/" + name}))
		}
	})
	return ctx, &pubsubHarness{client: client, input: inputPub, output: outputPub, sub: sub, sink: sink.Name}
}

// receive runs the handler on batches until the test ends.
func (p *pubsubHarness) receive(ctx context.Context, t *testing.T, h *ConversationHandler, settings gcp.BatchReceiveSettings) {
	t.Helper()
	h.evaluator.publisher = p.output
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- p.sub.ReceiveBatchWithResult(ctx, settings, h.HandleBatchWithResult)
	}()
	t.Cleanup(func() { cancel(); require.NoError(t, <-done) })
}

// reading waits for the reading of the event with the given id.
func (p *pubsubHarness) reading(ctx context.Context, t *testing.T, id string) *sigintv1.Reading {
	t.Helper()
	var request pubsubpb.PullRequest
	request.Subscription = p.sink
	request.MaxMessages = 10
	for ctx.Err() == nil {
		received, err := p.client.SubscriptionAdminClient.Pull(ctx, &request)
		require.NoError(t, err)
		for _, m := range received.GetReceivedMessages() {
			var reading sigintv1.Reading
			require.NoError(t, proto.Unmarshal(m.GetMessage().GetData(), &reading))
			if reading.GetEvent().GetId() == id {
				return &reading
			}
		}
	}
	require.FailNow(t, "no reading for event", id)
	return nil
}

func TestPubSubEvaluationPublishesCompleteSuccess(t *testing.T) {
	t.Parallel()
	ctx, p := newPubSubHarness(t)
	m := message()
	c := classifiertest.NewMock(t)
	c.On("Classify", mock.Anything, mock.Anything).Return(partialResult(false))
	h, _ := handler(t, m, partialSensors(), c, testenv.NewMeterProvider(t))
	p.receive(ctx, t, h, gcp.BatchReceiveSettings{MaxMessages: 1, MaxBytes: 1 << 20, MaxLatency: time.Millisecond})

	_, err := p.input.Publish(ctx, m).Get(ctx)
	require.NoError(t, err)

	reading := p.reading(ctx, t, m.GetMessageId())
	require.Equal(t, m.GetMessageId(), reading.GetEvent().GetId())
	require.Equal(t, "other", reading.GetSensorId())
	require.Len(t, reading.GetMultiLabel().GetSignals(), 1)
}

// partlyReadableMessages serves one message as unreadable, as the transcript
// store reports a transcript it cannot open, and records each request.
type partlyReadableMessages struct {
	rows       storedMessages
	unreadable uuid.UUID
	mu         sync.Mutex
	requests   [][]uuid.UUID
}

func (s *partlyReadableMessages) LoadMessages(ctx context.Context, org string, project uuid.UUID, ids []uuid.UUID) ([]transcriptstore.ListEvaluationMessagesRow, error) {
	s.mu.Lock()
	s.requests = append(s.requests, ids)
	s.mu.Unlock()
	rows, _ := s.rows.LoadMessages(ctx, org, project, ids)
	if !slices.Contains(ids, s.unreadable) {
		return rows, nil
	}
	return rows, &transcriptstore.UnreadableMessagesError{Messages: map[uuid.UUID]error{s.unreadable: errors.New("unreadable transcript")}}
}

func (s *partlyReadableMessages) loads(id uuid.UUID) (total, withOthers int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ids := range s.requests {
		if !slices.Contains(ids, id) {
			continue
		}
		total++
		if len(ids) > 1 {
			withOthers++
		}
	}
	return total, withOthers
}

// An unreadable message fails only its own event: the readable message
// delivered in the same batch is evaluated and acknowledged.
func TestPubSubUnreadableMessageFailsOnlyItsEvent(t *testing.T) {
	t.Parallel()
	ctx, p := newPubSubHarness(t)
	readable := message()
	unreadable, ok := proto.Clone(readable).(*conversationv1.MessageEvent)
	require.True(t, ok)
	unreadable.SetId(uuid.NewString())
	unreadable.SetMessageId(uuid.NewString())
	c := classifiertest.NewMock(t)
	c.On("Classify", mock.Anything, mock.Anything).Return(partialResult(false))
	h, _ := handler(t, readable, partialSensors(), c, testenv.NewMeterProvider(t))
	source := &partlyReadableMessages{rows: storedMessages{}, unreadable: uuid.MustParse(unreadable.GetMessageId())}
	for _, m := range []*conversationv1.MessageEvent{readable, unreadable} {
		row := storedMessage(m)
		source.rows[row.ID] = row
	}
	h.messages = source
	// Wait long enough that both events arrive in one batch.
	p.receive(ctx, t, h, gcp.BatchReceiveSettings{MaxMessages: 2, MaxBytes: 1 << 20, MaxLatency: 2 * time.Second})

	results := []gcp.PublishResult{p.input.Publish(ctx, readable), p.input.Publish(ctx, unreadable)}
	for _, r := range results {
		_, err := r.Get(ctx)
		require.NoError(t, err)
	}

	p.reading(ctx, t, readable.GetMessageId())
	total, withOthers := source.loads(uuid.MustParse(readable.GetMessageId()))
	require.Equal(t, 1, withOthers, "both events were delivered in one batch")
	require.Equal(t, 1, total, "the readable event was acknowledged, not redelivered")
}
