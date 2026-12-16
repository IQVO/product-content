//go:build integration

package kafka_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	kafkago "github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	tckafka "github.com/testcontainers/testcontainers-go/modules/kafka"

	kafkaconsumer "github.com/IQVO/product-content/internal/adapters/inbound/kafka"
	"github.com/IQVO/product-content/internal/adapters/outbound/memory"
	"github.com/IQVO/product-content/internal/application/readmodel"
	"github.com/IQVO/product-content/internal/application/usecases"
)

// ADR 0010: a consumer group that joins while its topic does not exist yet
// must pick the topic up once it appears, without a restart. The
// offer-availability consumer starts BEFORE its topic exists; the topic (and
// one valid event) appear afterwards; the read model must converge.
//
// The broker here has topic auto-creation DISABLED and the group coordinator
// is bootstrapped BEFORE the consumer starts. Both matter:
//
//   - A broker that auto-creates topics creates the topic from the consumer's
//     own metadata round trips, so the missing-topic window never exists.
//   - On a fresh cluster the FIRST group join fails for several seconds with
//     Group Coordinator Not Available (the internal offsets topic is still
//     bootstrapping); a topic appearing inside that window beats the first
//     successful join and masks the defect. A throwaway group bootstraps the
//     coordinator first, so the consumer's join succeeds immediately while its
//     topic is still missing: kafka-go's leader then assigns no partitions
//     and, with WatchPartitionChanges off (the default, and this repo's
//     reader), nothing ever triggers the rebalance when the topic appears.

var (
	noAutoCreateOnce    sync.Once
	noAutoCreateBrokers []string
	noAutoCreateErr     error
)

// startKafkaNoAutoCreate starts this file's dedicated Kafka container with
// auto.create.topics.enable=false.
func startKafkaNoAutoCreate(t *testing.T) []string {
	t.Helper()
	noAutoCreateOnce.Do(func() {
		ctx := context.Background()
		container, err := tckafka.Run(ctx, "confluentinc/confluent-local:7.6.1",
			tckafka.WithClusterID("product-content-topic-wait-itest"),
			testcontainers.WithEnv(map[string]string{"KAFKA_AUTO_CREATE_TOPICS_ENABLE": "false"}),
		)
		if err != nil {
			noAutoCreateErr = err
			return
		}
		t.Cleanup(func() { _ = container.Terminate(context.Background()) })
		noAutoCreateBrokers, noAutoCreateErr = container.Brokers(ctx)
	})
	if noAutoCreateErr != nil {
		t.Fatalf("start no-auto-create kafka container: %v", noAutoCreateErr)
	}
	return noAutoCreateBrokers
}

// TestOfferAvailabilityConsumerPicksUpTopicCreatedAfterStart is the red-first
// evidence for the topic-existence wait (ADR 0010): the consumer is started
// against a cluster where retailnetwork.offer-availability.events does not
// exist yet (a fresh cluster before offer-availability's first event); once
// the topic appears with one CatalogItemCreated, the item must become active.
func TestOfferAvailabilityConsumerPicksUpTopicCreatedAfterStart(t *testing.T) {
	brokers := startKafkaNoAutoCreate(t)
	bootstrapGroupCoordinator(t, brokers)

	clock := memory.NewClock(time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC))
	store := memory.NewStore(clock)
	deps := usecases.Deps{
		Contents: store.Contents(), Categories: store.Categories(), Items: store.Items(), Inbox: store.Inbox(), Outbox: store.Outbox(),
		UoW: store.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{},
	}
	// No createTopic here on purpose: the topic must NOT exist when the
	// consumer starts.
	group := fmt.Sprintf("product-content-late-itest-%d", time.Now().UnixNano())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumer := kafkaconsumer.NewOfferAvailabilityConsumer(brokers, group, usecases.Consumer{Deps: deps}, logger)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { defer close(done); _ = consumer.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done; _ = consumer.Close() })

	// Leave the consumer alone against the missing topic for a while: the
	// group join succeeds (the coordinator is up) and assigns nothing.
	time.Sleep(3 * time.Second)

	// The topic appears, with one valid event on it.
	createTopic(t, brokers[0], kafkaconsumer.OfferAvailabilityTopic)
	publish(t, brokers, kafkaconsumer.OfferAvailabilityTopic,
		kafkago.Message{Key: []byte("sku-late"), Value: created(t, "evt-late", "sku-late")})

	waitUntil(t, "the consumer picked the topic up after it appeared", func() bool {
		got, err := store.Items().Get(context.Background(), "sku-late")
		return err == nil && got.State == readmodel.ItemActive
	})
}

// bootstrapGroupCoordinator joins a throwaway group on a throwaway topic and
// commits one offset, so the cluster's group coordinator (the internal
// offsets topic) is fully up before the consumer under test starts.
func bootstrapGroupCoordinator(t *testing.T, brokers []string) {
	t.Helper()
	topic := fmt.Sprintf("bootstrap.itest-%d", time.Now().UnixNano())
	createTopic(t, brokers[0], topic)
	publish(t, brokers, topic, kafkago.Message{Key: []byte("boot"), Value: []byte("bootstrap")})
	r := kafkago.NewReader(kafkago.ReaderConfig{Brokers: brokers, Topic: topic, GroupID: "bootstrap-" + topic})
	defer func() { _ = r.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, err := r.FetchMessage(ctx)
	if err != nil {
		t.Fatalf("bootstrap reader: %v", err)
	}
	if err := r.CommitMessages(ctx, m); err != nil {
		t.Fatalf("bootstrap commit: %v", err)
	}
}

// createTopic creates a one-partition topic and waits for its leader.
func createTopic(t *testing.T, broker, topic string) {
	t.Helper()
	conn, err := kafkago.Dial("tcp", broker)
	if err != nil {
		t.Fatalf("dial broker: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.CreateTopics(kafkago.TopicConfig{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}); err != nil {
		t.Fatalf("create topic %s: %v", topic, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if parts, err := conn.ReadPartitions(topic); err == nil && len(parts) == 1 && parts[0].Leader.ID != 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("topic %s never got a leader", topic)
}

// publish writes msgs over a fresh Transport (kafka-go's default transport
// caches cluster metadata and would not see a topic created a moment ago).
func publish(t *testing.T, brokers []string, topic string, msgs ...kafkago.Message) {
	t.Helper()
	transport := &kafkago.Transport{}
	defer transport.CloseIdleConnections()
	w := &kafkago.Writer{Addr: kafkago.TCP(brokers...), Topic: topic, Balancer: &kafkago.Hash{}, RequiredAcks: kafkago.RequireAll, BatchTimeout: 10 * time.Millisecond, Transport: transport}
	defer func() { _ = w.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.WriteMessages(ctx, msgs...); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

// waitUntil polls cond for up to 60 s.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
