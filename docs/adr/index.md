---
id: index
title: Architecture decision records
sidebar_label: ADR index
slug: /
sidebar_position: 0
---

# Architecture decision records

| ADR | Title | Status |
|---|---|---|
| [0001](./0001-product-content-bounded-context.md) | Product Content is a bounded context of the storefront domain | Accepted |
| [0002](./0002-product-content-assumptions.md) | Aggregates, invariants and assumptions | Accepted (2026-10-25) |
| [0003](./0003-consumed-contracts-and-local-read-model.md) | Consumed contracts and the local CatalogItemView | Accepted (2026-10-25) |
| [0004](./0004-cloudevents-envelope-and-type-catalogue.md) | CloudEvents envelope and type catalogue | Accepted (2026-10-25) |
| [0005](./0005-fleet-observability-standard.md) | Adopt the fleet observability standard (logs, metrics, traces) | Accepted (2026-10-26) |
| [0006](./0006-a2a-inbound-adapter.md) | A2A inbound adapter | Accepted (2026-10-30) |
| [0007](./0007-adopt-fleet-rest-api-guideline.md) | Adopt the fleet REST API guideline | Accepted (2026-11-01) |
| [0008](./0008-read-only-mcp-server.md) | A read-only MCP server | Accepted (2026-11-14) |
| [0009](./0009-every-problem-type-has-a-replay-class.md) | Every problem type has a replay class; a RETRYABLE refusal is not stored | Accepted (2026-11-20) |
| [0010](./0010-the-consumer-waits-for-its-topic-before-joining.md) | The offer-availability consumer waits for its topic to exist before joining its group (topic metadata poll, no upper bound, clean cancel; `/readyz` unchanged) | Accepted (2026-12-15); additive; 0003's "a topic that does not exist yet is retried with backoff" did not hold for the group join — see status note |
| [0011](./0011-fleet-observability-standard-v2.md) | Fleet observability standard v2: one HTTP chain, pgx, producer and MCP spans, chart `ENVIRONMENT` | Accepted (2026-12-25) |

## Status notes

- ADR 0003 (consumed contracts) says a topic that does not exist yet is
  "retried with backoff". For the group join that was not true on kafka-go
  v0.4.51: a reader joined against a missing topic stayed silent until a restart.
  ADR 0010 closes that gap; the body of 0003 is unchanged.
