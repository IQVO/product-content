package kafka_test

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/product-content/internal/adapters/outbound/kafka"
	"github.com/IQVO/product-content/internal/application/outbox"
)

func TestSinkStartsOneProducerSpanPerMessageUnderTheStoredTrace(t *testing.T) {
	tp, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTracerProvider(tp); otel.SetTextMapPropagator(prop) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	otel.SetTextMapPropagator(propagation.TraceContext{})

	const stored = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	writer := &fakeWriter{err: errors.New("broker down")}
	err := kafka.Sink{W: writer}.Send(context.Background(),
		outbox.Message{Topic: "a", Headers: []outbox.Header{{Key: "traceparent", Value: stored}}},
		outbox.Message{Topic: "b"},
	)
	if err == nil {
		t.Fatal("want the write error")
	}

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("want 2 producer spans, got %d", len(spans))
	}
	for i, span := range spans {
		if span.SpanKind() != trace.SpanKindProducer || span.Status().Code != codes.Error {
			t.Errorf("span %d: kind %v status %v", i, span.SpanKind(), span.Status().Code)
		}
		sc := span.SpanContext()
		want := "00-" + sc.TraceID().String() + "-" + sc.SpanID().String() + "-01"
		headers := writer.got[i].Headers
		if len(headers) != 1 || string(headers[0].Value) != want {
			t.Errorf("message %d headers = %v, want one traceparent %s", i, headers, want)
		}
	}
	if got := spans[0].Parent().SpanID().String(); got != "00f067aa0ba902b7" {
		t.Errorf("parent = %s, want the stored span", got)
	}
}
