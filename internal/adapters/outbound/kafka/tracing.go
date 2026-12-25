package kafka

import (
	"context"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// producerTracerName is the instrumentation scope of the producer spans.
const producerTracerName = "product-content/outbound/kafka"

// messageCarrier adapts a message's headers to propagation.TextMapCarrier.
type messageCarrier struct{ msg *kafkago.Message }

var _ propagation.TextMapCarrier = messageCarrier{}

// Get returns the value of the first header with the key, or "".
func (c messageCarrier) Get(key string) string {
	for _, h := range c.msg.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// Set replaces the first header with the key, or appends one.
func (c messageCarrier) Set(key, value string) {
	for i := range c.msg.Headers {
		if c.msg.Headers[i].Key == key {
			c.msg.Headers[i].Value = []byte(value)
			return
		}
	}
	c.msg.Headers = append(c.msg.Headers, kafkago.Header{Key: key, Value: []byte(value)})
}

// Keys lists every header key present.
func (c messageCarrier) Keys() []string {
	keys := make([]string, 0, len(c.msg.Headers))
	for _, h := range c.msg.Headers {
		keys = append(keys, h.Key)
	}
	return keys
}

// startPublishSpan starts the producer span of one message, a child of the
// trace stored with its outbox row, and puts that span's context into the
// headers so the consumer span hangs under it.
func startPublishSpan(ctx context.Context, msg *kafkago.Message) trace.Span {
	propagator := otel.GetTextMapPropagator()
	ctx = propagator.Extract(ctx, messageCarrier{msg})
	ctx, span := otel.Tracer(producerTracerName).Start(ctx, msg.Topic+" publish",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(msg.Topic),
			semconv.MessagingOperationName("publish"),
		),
	)
	propagator.Inject(ctx, messageCarrier{msg})
	return span
}

// endPublishSpan records the write error, if any, and ends the span.
func endPublishSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "kafka write failed")
	}
	span.End()
}
