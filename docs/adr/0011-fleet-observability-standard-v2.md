# ADR 0011: Fleet observability standard v2

## Status

Accepted (2026-12-25). Extends ADR 0005.

## Context

ADR 0005 gave all three binaries telemetry, trace ids on logs, HTTP server
spans and consumer spans. Gaps remained: Postgres and Kafka publishing were
invisible in traces, MCP calls had no span, the three routers carried three
copies of the middleware chain (A2A without a request log, `/readyz` still
traced), A2A span names held client text, and the chart did not render
`ENVIRONMENT`. order-management ADR 0059 is the fleet reference.

## Decision

1. One HTTP chain, `httpobs.UseObservability`, on REST, MCP and A2A, with
   `/healthz` and `/readyz` out of spans, metrics and request logs.
   `internal/adapters/httpobs` replaces `inbound/requestlog`.
2. Every pgxpool is traced by `otelpgx` (statement text, no bound values) and
   records its pool statistics.
3. Every published message, including dead letters, has a producer span and
   carries that span's context in its headers. The failure logs of a consumed
   message and its dead-letter publish run under the consumer span.
4. Every MCP tool call and resource read has one span; errors mark it with the
   error slug only.
5. A2A skill spans are named after advertised ids only (`unknown` otherwise)
   and record the problem title, never the detail.
6. The chart renders `ENVIRONMENT` (value `environment`) on every component and
   refuses it through `extraEnv`.
7. A fitness test fails on a JSON log handler without trace ids or a pgxpool
   without a tracer.

No business metric is added: `content.products.published` (ADR 0005) stays.

## Consequences

- A trace now shows its queries and its publishes; the consumer span is a child
  of the producer span instead of the request span.
- A deployment that set `ENVIRONMENT` through `extraEnv` must use
  `environment` instead. Its default is `local`.

## Redaction

Error text can quote payload and row values, so none of these sinks records it raw: `outbound/pgtrace` redacts otelpgx errors (SQLSTATE kept), `cloudevents.DataAs` and `Decode` name only the kind and field of a decode failure, and consumer logs, spans and `x-dlq-error` use `errdesc.Safe`.
