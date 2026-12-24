# Mutation testing

Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`, section 4. Tool: gremlins v0.6.0 with `.gremlins.yaml`
(workers 1, timeout-coefficient 30, thresholds efficacy 99 and mutant-coverage 99, plain numbers, so the gate is live).

## Gates

| Where | What | When |
|---|---|---|
| `mutation-fast` job (`.github/workflows/ci.yml`) | `gremlins unleash` on every package matched by `./internal/domain/*/` (`category`, `content`, `shared`), one at a time, `|| exit 1`, under `ulimit -v 4000000`, 30 min timeout | every PR, blocking |
| `make mutation` | the same loop over `MUTATION_FAST_PKG := ./internal/domain/*/` | locally |
| `mutation` job (`.github/workflows/scheduled.yml`) / `make mutation-full` | `gremlins unleash ./internal/domain` | weekly schedule |

Every class-A domain package (`category`, `content`) and the class-B `shared` package is already mutated on PRs, so
wave 2 left ci.yml and the Makefile unchanged (a new domain package is gated as soon as it exists). Only the stale
HARNESS.md row ("one aggregate") was corrected.

## Measurements (wave 2, `go clean -testcache` first, private GOCACHE, `gremlins unleash <pkg>`)

| Package | Before (origin/develop) | After (this branch) | Gate 99/99 |
|---|---|---|---|
| `internal/domain/category` | 45 killed, 2 timed out, 0 lived, 0 not covered: 100% / 100% | 44 killed, 3 timed out, 0 lived, 0 not covered: 100% / 100% | pass |
| `internal/domain/content` | 76 killed, 0 lived, 0 not covered: 100% / 100% | 76 killed, 0 lived, 0 not covered: 100% / 100% | pass |
| `internal/domain/shared` | 31 killed, 0 lived, 0 not covered: 100% / 100% | 31 killed, 0 lived, 0 not covered: 100% / 100% | pass |

Timed-out mutants count as detected. They are the `inSubtree` loop mutants (`category.go:167:9`, `category.go:172:8`):
a negated loop guard spins forever. Measured on macOS under heavy machine load, one boundary mutant at `172:8` went from
KILLED to TIMED OUT between the two runs; the same mutant is killed either way. There are no equivalent survivors.

The model tests of the application layer and of the REST Idempotency-Key guard (see PBT.md, "Model-based coverage") are
outside `internal/domain`, so gremlins does not mutate their code. Hand mutations prove them instead (PBT.md lists them).
