package kafka

import (
	"context"
	"errors"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/product-content/internal/application/errdesc"
)

// consumerTracerName is the instrumentation scope of the consumer spans.
const consumerTracerName = "product-content/inbound/kafka"

// headerCarrier adapts a kafka-go header slice to propagation.TextMapCarrier
// for READING the W3C traceparent/tracestate the producer's outbox relay
// published, so the consumer span becomes a child of the span that enqueued the
// event. kafka-go has no OTel instrumentation of its own. It is read-only: Set
// is a no-op because a consumer never re-injects into the message it read.
type headerCarrier struct {
	headers []kafkago.Header
}

var _ propagation.TextMapCarrier = headerCarrier{}

// Get returns the value of the first header with the given key, or "".
func (c headerCarrier) Get(key string) string {
	for _, h := range c.headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// Set is a no-op: see the type comment.
func (c headerCarrier) Set(string, string) {}

// Keys lists every header key present.
func (c headerCarrier) Keys() []string {
	keys := make([]string, 0, len(c.headers))
	for _, h := range c.headers {
		keys = append(keys, h.Key)
	}
	return keys
}

// handleTraced runs one handling attempt of msg inside a consumer span named
// "<topic> process", parented to the trace carried in the message headers (a
// message without them starts a new trace). The ctx the handlers receive
// carries that span, so the use case's logs get its trace_id and any event the
// handler enqueues continues the same trace. A returned error marks the span.
func (c *Consumer) handleTraced(ctx context.Context, msg kafkago.Message) error {
	topic := msg.Topic
	if topic == "" {
		topic = c.Topic
	}
	ctx = otel.GetTextMapPropagator().Extract(ctx, headerCarrier{headers: msg.Headers})
	ctx, span := otel.Tracer(consumerTracerName).Start(ctx, topic+" process",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(topic),
			semconv.MessagingOperationName("process"),
		),
	)
	defer span.End()

	err := c.HandleMessage(ctx, msg.Value)
	if err != nil {
		span.RecordError(errors.New(errdesc.Safe(err)))
		span.SetStatus(codes.Error, errdesc.Safe(err))
		return &tracedError{err: err, span: span.SpanContext()}
	}
	return nil
}

// tracedError carries the span of the failed handling attempt, so the run
// loop, whose ctx predates the span, can log and dead-letter under it.
type tracedError struct {
	err  error
	span trace.SpanContext
}

func (e *tracedError) Error() string { return e.err.Error() }

func (e *tracedError) Unwrap() error { return e.err }

// failureContext returns ctx carrying the span of the attempt that produced
// err, or ctx unchanged when err carries none.
func failureContext(ctx context.Context, err error) context.Context {
	var traced *tracedError
	if errors.As(err, &traced) && traced.span.IsValid() {
		return trace.ContextWithSpanContext(ctx, traced.span)
	}
	return ctx
}

// sliceCarrier writes the trace context into an outgoing message's headers,
// replacing any header of the same key.
type sliceCarrier struct{ headerCarrier }

// Set replaces the first header with the key, or appends one.
func (c *sliceCarrier) Set(key, value string) {
	for i := range c.headers {
		if c.headers[i].Key == key {
			c.headers[i].Value = []byte(value)
			return
		}
	}
	c.headers = append(c.headers, kafkago.Header{Key: key, Value: []byte(value)})
}

// startDeadLetterSpan starts the producer span of one dead-letter publish and
// writes its context into msg's headers. Without an active span it continues
// the trace the source message carried.
func startDeadLetterSpan(ctx context.Context, msg *kafkago.Message) (context.Context, trace.Span) {
	propagator := otel.GetTextMapPropagator()
	if !trace.SpanContextFromContext(ctx).IsValid() {
		ctx = propagator.Extract(ctx, headerCarrier{headers: msg.Headers})
	}
	ctx, span := otel.Tracer(consumerTracerName).Start(ctx, msg.Topic+" publish",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(msg.Topic),
			semconv.MessagingOperationName("publish"),
		),
	)
	carrier := &sliceCarrier{headerCarrier{headers: msg.Headers}}
	propagator.Inject(ctx, carrier)
	msg.Headers = carrier.headers
	return ctx, span
}
