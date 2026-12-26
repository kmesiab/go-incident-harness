# Harness design contract

## 1. Purpose and scope

The model is a DevOps engineer at a Linux terminal. The harness supplies the
configured environment, passes native shell commands to it, returns results,
and records the investigation. The model owns investigation strategy and RCA.
The harness does not diagnose, rank hypotheses, invent evidence, or enforce a
report schema.

## 2. Components and dependency direction

| Component | Owns | Must not own |
| --- | --- | --- |
| `cmd/incident` | Argument parsing, signals, terminal input/output, dispatch | Provider, worker, database construction or investigation policy |
| `internal/application` | Composition, configuration validation, run/report/replay operations, report artifact export | Model protocol, shell parsing, SQL |
| `internal/config` | YAML validation, configured role/prompt, credential references and resolution | Worker lifecycle or model API calls |
| `internal/engine` | Investigation lifecycle and model decision loop | Docker, HTTP, SQLite, dependency construction |
| Engine command executor | Sentinel decision, exact terminal invocation, grouped history | Rewriting commands, package management or diagnosis |
| Engine run record | Run/event ordering, persistence via store contract | Database driver details |
| Engine budget/redaction | Cumulative usage accounting; redaction before model input or persistence | Provider completion caps, investigation strategy |
| `internal/model` | Chat Completions transport, wire protocol, prompt/history encoding, response decoding | Docker, SQL, command policy, diagnosis |
| `internal/worker` | Image preparation, container ownership, repository provisioning, inventory, terminal execution, Docker transport | Model API, investigation policy or durable incident records |
| `internal/memory` | Open/close configured store and read-only access | CLI formatting or investigation logic |
| `internal/store` | SQLite persistence and queries | Model, worker or CLI |
| `internal/contract` | Shared boundary values/interfaces and pure validation | Infrastructure imports, business workflows |

Direction: CLI → application → engine/config/model/worker/memory;
engine → contract; model and worker → contract; memory → config/store/contract;
config and store → contract. Contract has no internal dependencies. The CLI may
use the existing Sentinel terminal-approval adapter; it must not invoke the
engine directly. Infrastructure adapters never import one another. Go
architecture tests enforce direct internal package imports, selected infrastructure
import ownership, and CLI adapter use. They do not measure semantic cohesion or
replace code review.

Use concrete types and existing interfaces. Add an interface only at a
dependency boundary. Review function inputs, outputs and ownership.

## 3. Runtime invariants

- The only native model tool is the shell command. Pass its shell string as
  data to the configured shell; do not reinterpret, classify or rewrite it.
  Grouped calls run in order and receive matching results. Long-running
  commands return control without being killed by the observation window.
  Completed captures are recorded before removal; job updates do not replace
  previous tool results.
- Optional workstation software is an ordinary CLI supplied by the selected
  image or approved packages. The harness has no vendor-specific startup,
  protocol, or prompt injection for those tools. Harness-owned implementation
  and tests use Go; operator tools may use their native runtimes.
- Sentinel permits or denies commands; auto permits, prompt asks the operator.
  It does not install software or manage an escalation workflow.
- YAML selects the image, extra packages, tools, credentials and repositories.
  Git is baseline; extra packages use the image's native package manager.
  Only explicitly configured repositories may be pre-checked out, at the
  requested revision, with paths/revisions provided to the model.
- The selected approved image is pinned before use. Supply only explicitly
  configured worker credentials, never the host-only model API key. Do not
  attach host files or widen external privileges. Container isolation and
  provider-side read-only access are separate controls.
- The terminal output cap bounds model-facing results, not internal metadata.
  Preserve real errors, status and truncation; do not terminate the investigation
  merely because a command exits nonzero. Persist redacted events and final
  report. Run ID is available before provisioning. Clean up the worker on
  failure/cancellation and preserve the authoritative record.
- The engine alone enforces the optional cumulative usage limit. The model adapter reports usage without changing provider completion limits.
- The operator controls overall time, iterations, optional cumulative usage,
  and provider spend limits. Do not invent hidden restrictions or map an
  application-wide token ceiling to a provider output cap.
- Runtime instruction text is `prompts/incident.md` or operator-selected
  content; contributor instructions are never sent as runtime policy.

## 4. Implementation plan and acceptance

Complete these phases in order. Parallel work requires agreed interfaces.

| Phase | Required implementation | Acceptance evidence |
| --- | --- | --- |
| 1. Freeze behavior | Identify public CLI/YAML/tool schema and record actual prior benchmark revision. Separate contributor and runtime prompts. | Existing runtime prompt byte-for-byte unchanged; shipped configs reference it. |
| 2. Establish boundaries | Application service owns composition/run/report/replay; CLI delegates. Engine separates command execution, budget, redaction, event recording. Worker separates image, lifecycle, checkout, inventory, transport, terminal. Model separates wire types, request encoding, response handling. | Review production code for cohesion, single ownership, no reverse dependencies; dependency check passes. No public schema/behavior change. |
| 3. Verify behavior | Test each concrete regression and boundary; inspect and remove assertions that only exercise test scaffolding. | Evidence log names useful tests and weak/deleted tests. Actual Docker CI exercises worker startup, Git provisioning, shell, Playwright, package install, and cleanup. |
| 4. Review and release decision | Dedicated reviewer reads the diff and contract, identifies concrete violations; owner reviews unresolved findings. | Reply to each review thread, verify exact head CI, disclose remaining limitations. Do not declare enterprise qualification on this evidence. |

For each change, name the requirement, owner, interface and acceptance test.
Review architecture separately from tests. Verify live model performance with
the official grader, not unit tests.

## 5. Benchmark integrity

Use the published benchmark task revision, exact image digest, official
instruction, and normal harness CLI with a recorded launch YAML. Run the
baseline grader separately. Do not prime the worker with a repo unless YAML
explicitly lists it. Do not supply grader, answers, hints, or patch during
inference. Let the model perform its own work. Grade after the model exits.
Record actual model, exact prompt and config, tested commit, command/result
transcript, elapsed time, cost, and official reward. Report failures caused
by harness/setup as such. A changed task revision or prompt is a new
experiment, not an identical comparison. Obtain approval for paid runs;
preflight required dependencies before spending. Never infer a suite score
or validate a later revision from earlier selected tasks.

## 6. RFC requirements

The [original RFC](https://github.com/kmesiab/go-incident-harness/issues/1)
is the source of the initial requirements. Use this table to plan remaining
work and review changes. Later operator decisions supersede the proposed
working-directory field and unprivileged-only worker.

| Requirement | Implementation | Acceptance |
| --- | --- | --- |
| YAML and real Linux terminal | `config.Load`, `worker.Provision`, native shell | Docker CLI integration; no model substitute for a live experiment |
| Repositories | Explicit YAML checkouts, requested HEAD verified, descriptions and revisions in inventory | Checkout and revision tests; verify source in live RCA |
| Credential profiles and temporary access | Explicit pre-issued environment mappings for AWS, Azure, GitHub, MongoDB, Twilio and PostgreSQL | Mapping tests; **provider profile resolution, minting and revocation are not implemented**. A provider-specific mechanism requires an approved deployment identity and staging tests. |
| Run lifecycle and memory | Typed event/status values, SQLite ordered events and final result, run ID after committed start, atomic report export | SQLite rollback/read-only/replay tests and Docker cleanup |
| Source and launch records | Started event stores model, operator instruction hash, configured limits, image and repo intents. Inventory records resolved image and actual revisions. Events and final report have hashes. | Verify stored values against the actual run; no automatic external artifact digest index |
| Read-only access | Nonroot or container root, operator-managed egress and scoped external identities | Container tests; **real provider permission and egress verification remains open** |
| Known incident across two repos and a DB | Earlier synthetic pilot failed; no successful equivalent live benchmark on this revision | Run a real multi-source incident task without preloading answers; verify deployed SHA, schema, logs and RCA against ground truth. Include unavailable-source and healthy controls. |
| Diagnosis metrics | Two selected Terminal-Bench tasks passed on `f265c64` | **Latest revision has not been graded**. Record reward, time, tokens, commands and cost; do not infer suite score. |
| Dynamic skill retrieval | Not part of v1 | Compare only after baseline investigation is verified. |

Do not close the RFC as fully implemented while any required acceptance item
remains open. Live inference and provider staging tests need authorized
credentials and a budget. Passing Go/Docker CI does not close those items.
