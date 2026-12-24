# Property-based and fuzz tests

> Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`. Run: `make prop` (rapid, 1000 checks), `make fuzz-smoke` (every `Fuzz*`, 10s each).

## Fuzz targets (Go native fuzzing)

| Target | Package | Contract |
|---|---|---|
| `FuzzDecodeStrictAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/a2a` | FuzzDecodeStrictAcceptsOnlyOneJSONValue: any bytes either decode or are rejected; an accepted document is one JSON value (trailing data, including a stray closing bracket, is never accepted), or empty (documented: an absent docume |
| `FuzzGetProductContentArgs` | `internal/adapters/inbound/a2a` | FuzzGetProductContentArgs: whatever the agent sends as the skill's arguments never panics the skill, never reaches an internal error (the fakes cannot fail), and an answer exists only for the one stored item: a blank id is invalid |
| `FuzzListCategoriesArgs` | `internal/adapters/inbound/a2a` | FuzzListCategoriesArgs: list_categories takes no arguments, so it answers exactly when the arguments are absent or one JSON value that holds no field. |
| `FuzzGetProductContentTool` | `internal/adapters/inbound/mcp` | FuzzGetProductContentTool: any catalogItemId never panics the tool; it answers only for the one stored item, and every refusal is a typed tool error (invalid-argument or not-found), never an internal one. |
| `FuzzDecodeJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | FuzzDecodeJSONAcceptsOnlyOneJSONValue: any request body either decodes or is rejected; an accepted body is exactly one JSON value (trailing data, including a stray closing bracket, is never accepted). |
| `FuzzContainsNULAgreesWithJSONStrings` | `internal/adapters/inbound/http` | FuzzContainsNULAgreesWithJSONStrings: containsNUL never panics on any bytes, and for a JSON string it agrees with the string itself (raw NUL byte or the \u0000 escape found; an escaped backslash followed by "u0000" is not a NUL). |
| `FuzzDecodeCursor` | `internal/adapters/inbound/http/page` | FuzzDecodeCursor: any string is either rejected with ErrInvalidCursor or decodes to a position with a non-empty id that re-encodes to a cursor decoding to the same position. |
| `FuzzLimitAndCursorQuery` | `internal/adapters/inbound/http/page` | FuzzLimitAndCursorQuery: any raw query string never panics the query readers, and Limit only ever returns a value inside 1..MaxLimit. |
| `FuzzConsumersHandleEventData` | `internal/adapters/inbound/kafka` | FuzzConsumersHandleEventData: a valid CloudEvents envelope around ANY data never panics the consumer; with never-failing fakes the outcome is nil or the poison classification (never a bare retryable error), and the catalogue view  |
| `FuzzConsumersHandleRawMessage` | `internal/adapters/inbound/kafka` | FuzzConsumersHandleRawMessage: any bytes on the topic never panic the consumer and are never an error (a non-CloudEvent is logged and skipped). |
| `FuzzRestoreCategoryTree` | `internal/domain/category` | FuzzRestoreCategoryTree: any snapshot either restores to a tree that satisfies every stored-tree rule (and restores again to itself) or is refused as an invalid snapshot; nothing panics and the verdict matches the independent stat |
| `FuzzRestoreContent` | `internal/domain/content` | FuzzRestoreContent: any snapshot either restores to content that keeps the stored-row rules (PUBLISHED is complete and published, only RETIRED has a reason and a retirement instant, the published revision never passes the revision |
| `FuzzValidURL` | `internal/domain/content` | FuzzValidURL: whatever the string, validURL never panics, and a URL it accepts is padding-free, within MaxURL bytes, and an absolute http or https URL with a host. |

## Properties (pgregory.net/rapid)

| Test | Package | Property |
|---|---|---|
| `TestCheckItemIDClassifiesProp` | `internal/adapters/inbound/mcp` | TestCheckItemIDClassifiesProp: a blank id is invalid-argument, one over 128 bytes or carrying a NUL is not-found, every other id passes. The ids are built per class, not derived from the rule. |
| `TestCursorRoundTripProp` | `internal/adapters/inbound/http/page` | TestCursorRoundTripProp: Decode(Encode(p)) == p for every position with a non-empty id. |
| `TestPagesConcatenateToTheFullListProp` | `internal/adapters/inbound/http/page` | TestPagesConcatenateToTheFullListProp: walking a keyset-ordered collection page by page returns every row once, in order, never more than `limit` per page, and ends on a page without a cursor. |
| `TestLimitProp` | `internal/adapters/inbound/http/page` | TestLimitProp: Limit accepts exactly the integers 1..MaxLimit and rejects everything else. |
| `TestCategoryTreeModelProp` | `internal/domain/category` | TestCategoryTreeModelProp: random create, move, rename and republish commands keep the tree equal to its model (paths, order, depth, unique sibling names, no cycle, one version per command); a refused command changes nothing and r |
| `TestProductContentLifecycleModelProp` | `internal/domain/content` | TestProductContentLifecycleModelProp: random revise, publish, retire, discard and retire-on-discontinue commands keep the aggregate equal to its lifecycle model; a refused command changes nothing and raises no event; the snapshot  |
| `TestCreateProp` | `internal/domain/content` | TestCreateProp: Create answers the first failing rule (id, item, then the body) and otherwise returns DRAFT content at revision 1 and version 1 holding a copy of the body. |
| `TestValidURLProp` | `internal/domain/content` | TestValidURLProp: an absolute http(s) URL with a host, no padding and at most MaxURL bytes is valid; a relative one, another scheme, padding or an over-long URL is not. |
| `TestValidIDProp` | `internal/domain/shared` | TestValidIDProp: 1..MaxID characters from A-Z a-z 0-9 . _ : - starting with a letter or digit are valid; empty, over-long, a leading separator, or any other character (space, slash, non-ASCII, control) is not. |
| `TestValidTextNProp` | `internal/domain/shared` | TestValidTextNProp: trimmed, non-blank text without control characters is valid up to the limit counted in characters (not bytes); padding, blank, a control character or one character over is not. |
| `TestUTCProp` | `internal/domain/shared` | TestUTCProp: UTC keeps the instant to the microsecond, is idempotent, always answers in UTC and keeps the zero time zero. |

## Not covered, and why

- Aggregates and consumers not listed above have example and BDD tests only; they are the next targets.
- Projector replay and database-backed behaviour: integration tests (testcontainers) cover them.

## Findings

- decodeJSON (REST) and the A2A decodeStrict accepted a body with a stray closing bracket (`{}}`); fixed with a second-token EOF check, pure bug fix, seeds in the fuzz targets.
- Observation: the Kafka fuzz runs on the in-memory store, which never fails, so every outcome is nil or the poison classification; a transient store error (retried with backoff, then dead-lettered) is not reachable there and is covered by consume_loop_test.go.
- Observation: the NUL / over-128 id guard in A2A and MCP only matters for Postgres text columns; with memory fakes the fuzz oracles pin the guard through its documented answer (not-found with the fixed detail text), not through the store.
- Observation: ErrTooManyCategories (5000 categories) is not reached by the category model test (bounded generator); it stays covered by the example test.
- Finding (fixed, nightly FuzzConsumersHandleEventData): a spec-valid envelope with a number outside float64 (`1E1000`) in `data`, with `data` before `datacontenttype`, was rejected by the CloudEvents SDK and acked as "not a CloudEvent" (neither dead-lettered nor applied). fixed in the shared helper `cloudevents.Decode` (harness-template decision 0003: it retries without `data` and attaches its raw bytes), so no consumer-local workaround remains; seed `testdata/fuzz/FuzzConsumersHandleEventData/seed-1e1000`, regression `envelope_order_test.go`. The oracle is unchanged.

- cloudevents.Decode tolerates member order and numbers beyond float64 inside `data` (harness-template decision 0003): the SDK failed the envelope, dropped the members after `data` or cut `data` short, so a valid event was rejected as not-a-CloudEvent. `cloudevents_order_test.go` pins it.
- Nightly fuzz crash (run 50471006102, fixed by the Decode change above): `FuzzConsumersHandleEventData` failed on a `CatalogItemCreated` envelope with `data` = `1E1000` (the fuzz envelope puts `data` before `specversion`); the consumer skipped it as not-a-CloudEvent instead of classifying it poison. With the tolerant Decode it is poison as the oracle expects; the crasher is kept as seed `internal/adapters/inbound/kafka/testdata/fuzz/FuzzConsumersHandleEventData/1bb9a72cbc923787`.

## Model-based coverage

Wave 2 (fleet rule sections 1-2). Every package of `internal/domain/*` and the main use-case layer, classified:

| Package | Class | Test | What it checks |
|---|---|---|---|
| `internal/domain/content` (ProductContent) | A, stateful aggregate | `TestProductContentLifecycleModelProp` + `...PropCoverage` (upgraded) | create (next life after RETIRED), reviseDraft, reviseContent, publish (ok / no-op / refused), retire, discard, retireOnDiscontinue, persist and an `advance` action, legal and illegal in every state; errors by `errors.Is`, refused = unchanged state and no event; every event equal to the model's (version, instant, revision, body); invariant: view of every getter, pubRev <= rev, PUBLISHED complete, `Restore(Snapshot())` also re-zoned, no getter/snapshot/event/Restore shares a slice |
| `internal/domain/category` (CategoryTree) | A, stateful aggregate | `TestCategoryTreeModelProp` + `...PropCoverage` (upgraded) | create, move, rename, republish, persist plus `grow` (chain under the deepest node) and `collide` (rename/move onto a same-named sibling), each refusal kind; every CategoryTreePublished equal to the model's ordered tree, version and instant; invariant: listing equals the model, `Restore(Snapshot())` also re-zoned, no list shares the tree's state |
| `internal/domain/shared` | B, pure value rules | `TestValidIDProp`, `TestValidTextNProp`, `TestUTCProp` (wave 1) | unchanged: invariants, boundaries and idempotence already cover it (100% mutation score) |
| `internal/application/usecases` | A, application layer | `TestContentServiceModelProp` + `...PropCoverage` (new) | every content and category use case and both consumers over the memory adapters; a redelivered CloudEvents id (the consumer's idempotency key) changes and publishes nothing; stored content, catalogue view, inbox, publish metrics and every outbox event (real `kafka.Encoder` + `cloudevents.Decode`: type, subject, revision / tree version, count) match the model |
| `internal/application/usecases` (CatalogItemView projection) | C, replay | `TestCatalogItemViewReplayProp` (new) | the view is a function of the SET of consumed events: another order or redelivered ids give the same view and claim each id once |
| `internal/adapters/inbound/http` (Idempotency-Key guard) | A, router | `TestIdempotencyKeyModelProp` + `...PropCoverage` (new) | the guard lives in the REST adapter, so its model drives the real router (`httptest.NewRecorder`): a stored key replays the byte-identical answer with `Idempotency-Replayed: true` and writes nothing; a released (RETRYABLE) answer wrote nothing and its retry runs again; another request under a stored key is 409 `idempotency-key-reused`; a missing key is 400; an expired key (TTL) runs again. Stored-or-not comes from the catalogue's replay class (`Catalogue()`), not a copied table |
| `internal/application/{ports,views,idempotency,readmodel,outbox}` | E | none | interfaces, DTO mappers and constants; exercised through the tests above |
| decoders (REST bodies, cursor, A2A, MCP, Kafka envelopes, Restore) | D | wave-1 fuzz targets | unchanged (see the fuzz table) |

Generator coverage: each `...PropCoverage` twin asserts that every action outcome (each refusal kind included) ran and every non-initial state was reached at rapid's default 100 checks (gremlins runs without `-rapid.checks`). Each passed `-count=200`. The service twin pools three runs (a single run occasionally misses the rarest outcome); the plain properties stay single runs. The lifecycle and service models use an `advance` action (the real next happy-path command through the same checked helpers) because uniform draws end most runs in a terminal command before PUBLISHED; the content model starts a new life after RETIRED for the same reason. The domain models hand every command an instant in a non-UTC zone with a sub-microsecond part, so "stored in UTC at microsecond precision" is checked, not assumed.

Hand mutations (each property failed and shrank, then reverted; `go test -overlay`, worktree untouched): content Retire with the wrong reason, a DRAFT discontinue raising an event, Restore not normalising publishedAt, Snapshot sharing the body, Publish sharing the body with its event, the retired event stamped with publishedAt, touch keeping the caller's zone; category event sharing the internal list, event stamped with the raw `now`, Restore not normalising updatedAt, case-sensitive sibling names; use cases: discontinue not publishing ProductContentRetired, CatalogItemCreated marking the item discontinued, a no-op publish counted as published, a DRAFT revised through ReviseContent; router: no `Idempotency-Replayed` header, RETRYABLE problems stored, the fingerprint check skipped; memory catalogue view reviving a discontinued item. All killed. Equivalent hand mutant noted: routing RETIRED content to ReviseContent instead of ReviseDraft (both answer ErrContentRetired).

Observations (wave 2):
- O-MB1: `CatalogItemView.UpdatedAt` keeps the instant of the FIRST applied created/discontinued event, so it depends on arrival order (the state does not). Not changed; the replay property compares the state only.
- O-MB2: `content.ErrItemDiscontinued` on publish is unreachable through the use cases: discontinuing an item retires its content first, so publish answers `content-retired`. The domain model still checks it.
