# ADR 0010: The offer-availability consumer waits for its topic before joining its group

## Status

Accepted (2026-12-15). Additive: no contract, schema, environment variable or
readiness change. Applies the fleet fix first made in inbound-receiving (its
ADR 0028) to the one group consumer of this repository. It leaves the
readiness rule exactly as it is: `/readyz` checks that a broker answers, not
that any topic exists. Qualifies [ADR 0003](./0003-consumed-contracts-and-local-read-model.md)
(consumed contracts), whose body is unchanged: see the status note in the
[index](./index.md).

## Context

`cmd/api` runs one consumer group member over
`retailnetwork.offer-availability.events` (`NewOfferAvailabilityConsumer`, ADR
0003). That topic belongs to another bounded context and does not exist on a
fresh cluster until offer-availability publishes its first event (the broker
auto-creates topics on first write; this service never creates one). The
consumer can therefore start before its topic exists, and on kafka-go v0.4.51
that is unrecoverable without a restart:

- `kafkago.NewReader` starts the consumer group join at **construction**,
  not at the first fetch.
- kafka-go's group leader tolerates a missing topic and returns a generation
  with **empty assignments**.
- `WatchPartitionChanges` is off (the default, and this repository's reader),
  so nothing triggers the rebalance when the topic later appears: the
  heartbeat keeps the empty generation alive and the reader stays silent.

Content could then never be created for new items (`422 unknown-catalog-item`
forever) while offer-availability publishes happily. ADR 0003 said "a topic
that does not exist yet [is] retried with backoff"; that holds for fetch
errors on a joined reader, not for the group join.

Red-first evidence: `TestOfferAvailabilityConsumerPicksUpTopicCreatedAfterStart`
(`internal/adapters/inbound/kafka/topic_wait_integration_test.go`) starts the
real consumer against a testcontainers Kafka
(`confluentinc/confluent-local:7.6.1`, `auto.create.topics.enable=false`)
before the topic exists, creates the topic 3 s later and publishes one valid
`CatalogItemCreated`. On unmodified `develop` it fails:
`topic_wait_integration_test.go:106: timed out waiting for the consumer picked
the topic up after it appeared` (after the 60 s helper timeout); with the wait
it passes.

Two near-misses hide the defect on other setups, and the test is built around
them:

- On a broker with `auto.create.topics.enable=true` the consumer's own
  metadata round trips create the topic, so the missing-topic window never
  exists.
- On a fresh cluster the FIRST group join fails for several seconds with
  `[15] Group Coordinator Not Available` while the internal offsets topic
  bootstraps; a topic appearing inside that window beats the first successful
  join and masks the defect. The test bootstraps the coordinator with a
  throwaway group first.

## Decision

1. `Consumer.Run` waits (`topicWait`) until the consumed topic exists with a
   leader, polling the broker metadata, and only then builds its reader
   (`lazyReader`): the join starts inside `kafkago.NewReader`, so the reader
   must not exist before the wait ends. `newConsumer` no longer builds the
   reader; `Run` does, exactly once. A `Reader` injected on the struct
   (unit-test fakes) is used as-is, so the existing unit tests are unchanged.
2. Sites covered: every group-joining `kafkago.NewReader` in the repository.
   There is one: `newConsumer` in `internal/adapters/inbound/kafka/consumer.go`,
   used by the offer-availability consumer, the only consumer. The consumer
   reads a single topic, so it waits for that one topic. The `NewReader` calls
   in `internal/testing/kafkatest` (`ReadN`, `ReadFrom`) are group-less
   partition readers used by tests: not sites, left as they are.
3. Wait semantics: capped exponential backoff (250 ms doubling to 5 s), **no
   upper bound**, one INFO log per ~10 s naming the missing topics
   (`consumed topics do not exist yet; the consumer group has not joined`), and
   a cancelled context returns the context error (a clean stop: `cmd/api`
   already treats `context.Canceled` as a normal stop). A probe error (broker
   down at boot) is retried exactly like a missing topic.
4. The probe never creates a topic. Each poll uses a FRESH `kafkago.Transport`
   (a shared transport serves metadata from its cached layout and would keep
   answering "does not exist" after the topic appeared); the transport's own
   discovery request asks for all topics and never names, or auto-creates, a
   missing one.
5. Topics stay OUT of `/readyz`. The wait sits in the consumer start path only.

## Consequences

- A fresh cluster converges without a pod restart: offer-availability's first
  event creates the topic, the wait ends, the group joins, content can be
  created for the new items.
- A Kafka outage at boot is absorbed by the wait, which retries (logging at
  most every ~10 s). A broker going away AFTER a successful join is unchanged.
- `Close()` before `Run`, or during the wait, releases only the DLQ writer.
- The dead-letter topic (`...events.dlq`) is a writer concern and is untouched.
- The wait is a local copy (no shared module across repositories), as in the
  other fleet repositories that adopt it.

## Out of scope

- A `/readyz` change (rejected: readiness checks the broker, not the topics).
- kafka-go's `WatchPartitionChanges` as the alternative: a broader behavioural
  change than waiting once at startup, not verified against this defect.
- Topic creation by the service.
