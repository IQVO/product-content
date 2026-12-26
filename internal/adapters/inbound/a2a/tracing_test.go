package a2a

import (
	"fmt"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestSkillSpansNeverCarryClientText(t *testing.T) {
	previous := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))

	w := newWire(t, newHarness(t).a2aDeps())
	w.skill(t, "client-chosen-secret", map[string]any{})

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("want one skill span, got %d", len(spans))
	}
	span := spans[0]
	if span.Name() != "a2a.skill unknown" || span.Status().Code != codes.Error || len(span.Events()) == 0 {
		t.Errorf("span %q status %v events %d", span.Name(), span.Status().Code, len(span.Events()))
	}
	if dump := fmt.Sprint(span.Attributes(), span.Events(), span.Status()); strings.Contains(dump, "client-chosen-secret") {
		t.Errorf("client text reached the span: %s", dump)
	}
}
