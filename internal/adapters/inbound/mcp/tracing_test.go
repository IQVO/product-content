package mcp_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestToolCallsAndResourceReadsHaveOneSpanEach(t *testing.T) {
	previous := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))

	_, deps := newDeps()
	session := connectSession(t, readDeps(deps))
	call(t, session, "list_categories", map[string]any{})
	call(t, session, "get_product_content", map[string]any{"catalogItemId": "client-chosen-secret"})
	if _, err := session.ReadResource(context.Background(), &sdk.ReadResourceParams{
		URI: "warehouse://product-content/contents/client-chosen-secret",
	}); err == nil {
		t.Fatal("want a not-found resource error")
	}

	got := map[string]codes.Code{}
	for _, s := range recorder.Ended() {
		got[s.Name()] = s.Status().Code
		if dump := fmt.Sprint(s.Events(), s.Status()); strings.Contains(dump, "client-chosen-secret") {
			t.Errorf("client text reached span %q: %s", s.Name(), dump)
		}
	}
	want := map[string]codes.Code{
		"mcp.tool list_categories":     codes.Unset,
		"mcp.tool get_product_content": codes.Error,
		"mcp.resource product content": codes.Error,
	}
	for name, code := range want {
		if status, ok := got[name]; !ok || status != code {
			t.Errorf("span %q: present %v status %v, want %v (have %v)", name, ok, status, code, got)
		}
	}
}
