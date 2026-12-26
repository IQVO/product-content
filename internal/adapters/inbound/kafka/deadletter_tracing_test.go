package kafka_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	ce "github.com/cloudevents/sdk-go/v2/event"
	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	kafkaconsumer "github.com/IQVO/product-content/internal/adapters/inbound/kafka"
	"github.com/IQVO/product-content/internal/adapters/outbound/telemetry"
)

type captureDLQ struct{ got []kafkago.Message }

func (w *captureDLQ) WriteMessages(_ context.Context, msgs ...kafkago.Message) error {
	w.got = append(w.got, msgs...)
	return nil
}

func (w *captureDLQ) Close() error { return nil }

func TestDeadLetterHasAProducerSpanAndTheFailureLogsCarryTheTrace(t *testing.T) {
	tp, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTracerProvider(tp); otel.SetTextMapPropagator(prop) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	otel.SetTextMapPropagator(propagation.TraceContext{})

	var logs bytes.Buffer
	dlq := &captureDLQ{}
	reader := &probeReader{
		msg: kafkago.Message{
			Topic: "t", Value: message(t, "e1", probeType, map[string]any{}),
			Headers: []kafkago.Header{{Key: "traceparent", Value: []byte(publisherTraceparent)}},
		},
		committed: make(chan struct{}),
	}
	consumer := &kafkaconsumer.Consumer{
		Name: "probe", Topic: "t", Reader: reader, DLQ: dlq,
		Logger: slog.New(telemetry.WithTraceContext(slog.NewJSONHandler(&logs, nil))),
		Retry:  kafkaconsumer.RetryPolicy{Initial: time.Millisecond, Max: time.Millisecond},
		Handlers: map[string]kafkaconsumer.HandlerFunc{probeType: func(context.Context, ce.Event) error {
			return errors.New("database down")
		}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumer.Run(ctx) }()
	select {
	case <-reader.committed:
	case <-time.After(5 * time.Second):
		t.Fatal("the message was never committed")
	}
	cancel()
	<-done

	var producer sdktrace.ReadOnlySpan
	for _, s := range recorder.Ended() {
		if s.SpanKind() == trace.SpanKindProducer {
			producer = s
		}
	}
	if producer == nil || len(dlq.got) != 1 {
		t.Fatalf("want one dead letter with a producer span, got %d messages", len(dlq.got))
	}
	traceID := producer.SpanContext().TraceID().String()
	if traceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("producer span trace = %s, want the publisher's", traceID)
	}
	var parents []string
	var header string
	for _, h := range dlq.got[0].Headers {
		if h.Key == "traceparent" {
			parents = append(parents, string(h.Value))
			header = string(h.Value)
		}
	}
	if len(parents) != 1 || !strings.Contains(header, producer.SpanContext().SpanID().String()) {
		t.Errorf("dead letter traceparent = %v, want the producer span only", parents)
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if !strings.Contains(line, `"trace_id":"`+traceID) {
			t.Errorf("log line without the trace id: %s", line)
		}
	}
}
