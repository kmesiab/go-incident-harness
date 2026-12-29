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
| `internal/application` | Composition, run/report/replay operations and Markdown export | Model protocol, shell parsing, SQL |
| `internal/config` | YAML decoding and validation, assignment input, role, prompt and credential resolution | Worker lifecycle or model API calls |
| `internal/engine` | Investigation lifecycle and model decision loop | Docker, HTTP, SQLite, dependency construction |
| Engine command executor | Sentinel decision, exact terminal invocation, grouped history | Rewriting commands, package management or diagnosis |
| Engine run record | Run/event ordering, persistence via store contract | Database driver details |
| Engine budget/redaction | Cumulative usage accounting and redaction before model input or persistence | Provider completion caps, investigation strategy |
| `internal/model` | Chat Completions transport, wire protocol, prompt/history encoding, response decoding | Docker, SQL, command policy, diagnosis |
| `internal/worker` | Image preparation, container ownership, repository provisioning, inventory, terminal execution, Docker transport | Model API, investigation policy or durable incident records |
| `internal/store` | SQLite persistence and read-only recovery | Model, worker or CLI |
| `internal/contract` | Shared boundary values/interfaces and pure validation | Infrastructure imports, business workflows |

The [CLI](../cmd/incident/main.go) loads configuration and dispatches to the
[application](../internal/application/service.go). It wires the terminal
approval callback but never calls the investigation loop directly. The
application composes the engine, model client, Docker worker and SQLite store.
These components share [contract types](../internal/contract/contract.go).
The contract has no internal dependencies. Adapters never import one another.

`make thin` checks direct production imports against the
[dependency rules](../.github/dependencies.awk) and counts every physical
Go line. The repository limit is 3,237 lines. Review component responsibilities
in the diff as well. Use concrete types except at dependency boundaries.

## 3. Runtime invariants

- The single model tool is `command` with one string argument, `shell`.
  The harness copies command text from the tool call to the terminal and
  does not reject a command for JSON shape, key names, or tool function
  name. The terminal decides whether the command works. A call with no
  command text is rejected as `empty_command`, because an empty string
  succeeds in the shell without doing anything.
  Each command starts in the configured directory, the image working
  directory or, if neither is set, `/workspace`. Pass its shell string as
  data to the configured shell without reinterpreting or rewriting it.
  Grouped calls run in order and receive matching results. Long-running
  commands return control without being killed by the observation window.
  Record completed captures before removal. Include all previous commands,
  results and job updates in each model request.
- Optional workstation software is an ordinary CLI supplied by the selected
  image or approved packages. The harness has no vendor-specific startup,
  protocol, or prompt injection for those tools. Harness-owned implementation
  and tests use Go. Operator tools may use their native runtimes.
- Sentinel permits commands in `auto` mode and asks the operator in `prompt` mode.
  It does not install software or manage an escalation workflow.
- YAML selects the image, extra packages, tools, credentials and repositories.
  Configured checkouts require Git. Extra packages use the image's native package manager.
  Only explicitly configured repositories may be pre-checked out, at the
  requested revision, with paths/revisions provided to the model.
- The selected approved image is pinned before use. Supply only explicitly
  configured worker credentials, never the host-only model API key. Do not
  attach host files or widen external privileges. Container isolation and
  provider-side read-only access are separate controls.
- The terminal output cap bounds model-facing results, not internal metadata.
  Preserve errors, status and truncation. A nonzero command exit alone
  does not end the investigation. Persist redacted events and final
  report. Run ID is available before provisioning. Clean up the worker on
  failure/cancellation and preserve the authoritative record.
- The engine alone enforces the optional cumulative usage limit. The model
  adapter reports usage, including `usage.cost` when the provider returns it,
  without changing provider completion limits. The engine stores that cost
  with the matching token count and sums it exactly. Missing cost is unknown.
- The operator controls overall time, iterations, optional cumulative usage,
  and provider spend limits. Do not invent hidden restrictions or map an
  application-wide token ceiling to a provider output cap.
- Runtime instruction text is `prompts/incident.md` or operator-selected
  content. Keep contributor instructions out of runtime policy.

## 4. Change review and acceptance

1. Identify the changed CLI, [YAML](configuration.md), tool schema, prompt or
   storage behavior. Specify the expected behavior and how to verify it.
2. Trace the assignment through the model request, approval, command, result,
   SQLite write and cleanup. Keep one owner for each decision. A run ID is
   printed after the first event commits. Only a finalized result can be
   exported as Markdown.
3. Exercise success and failure at the affected boundary. Run `make check`
   and verify [Docker integration](../tests/integration/cli_test.go) on the
   published tree. The integration provider is scripted. Use the official
   grader to assess model performance.
4. Have a reviewer check the diff against this contract. Fix confirmed bugs
   and run the tests again. Record the commit, test results, cost and what
   remains untested.

## 5. Benchmark integrity

Use the published benchmark task revision, exact image digest, official
instruction, and normal harness CLI with a recorded launch YAML. Run the
baseline grader separately. Do not prime the worker with a repo unless YAML
explicitly lists it. Do not supply grader, answers, hints, or patch during
inference. Let the model perform its own work. Grade after the model exits.
Record actual model, exact prompt and config, tested commit, command/result
transcript, elapsed time, cost, and official reward. Report failures caused
by harness/setup as such. A changed task revision or prompt is a new
experiment, not an identical comparison. Obtain approval for paid runs and
check required dependencies before spending. Never infer a suite score
or validate a later revision from earlier selected tasks.

## 6. RFC requirements

The table compares [RFC #1](https://github.com/kmesiab/go-incident-harness/issues/1)
with the current implementation. See the [configuration reference](configuration.md)
for the supported settings.

| Requirement | What works today | What still needs testing |
| --- | --- | --- |
| YAML and Linux terminal | [Docker integration](../tests/integration/cli_test.go) runs the CLI with a Linux shell, package installation, Playwright and background jobs. | Verify each deployment's actual image and tools. |
| Repositories | Only listed repositories are preloaded. Integration checks a pinned commit. Inventory records resolved commits and access gaps. | Match sources to deployed revisions during a live investigation. |
| Credentials and read-only access | Six [profiles](configuration.md#credentials) pass credentials from the host to the worker. The harness does not issue, renew or revoke them. | Check provider permissions and outbound network access in staging. |
| Run lifecycle and storage | SQLite stores ordered events and final results. The [CLI recovery test](../cmd/incident/main_test.go) checks that a failed launch leaves a readable report and event log. | Restore a backup and verify the saved runs. |
| Source and launch records | Start metadata includes the model, instruction hash, limits, configured image and repository requests. Inventory adds image and checkout IDs. The store hashes serialized events and results. | Check the recorded IDs against the deployed image and source revisions. |
| Known incident across two repositories and a database | The first test used a simulated incident and failed. A live investigation remains unverified. | Verify deployed revision, schema, logs and diagnosis against ground truth. Include healthy and unavailable-source controls. |
| Diagnosis metrics | [Three Terminal-Bench tasks](../benchmarks/README.md) measured changes to files on `643cc6b`. | Check the diagnosis and evidence against a known incident. |
| Dynamic skill retrieval | Outside v1. | Establish the baseline before comparing retrieval strategies. |

Keep the RFC open until the required tests pass. Get approval before using
paid models or accessing staging systems.
