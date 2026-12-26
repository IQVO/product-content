package mcp

import (
	"context"
	"errors"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// tracerName is the instrumentation scope of the MCP spans.
const tracerName = "github.com/IQVO/product-content/internal/adapters/inbound/mcp"

// startSpan starts the span of one tool call or resource read.
func startSpan(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return otel.Tracer(tracerName).Start(ctx, name, trace.WithAttributes(attrs...))
}

// failSpan marks span failed with the error's slug only: the detail of a tool
// error can quote model-supplied input.
func failSpan(span trace.Span, err error) {
	slug, _, found := strings.Cut(err.Error(), ": ")
	if !found || strings.Contains(slug, " ") {
		slug = "invalid-request"
	}
	span.RecordError(errors.New(slug))
	span.SetStatus(codes.Error, slug)
}
