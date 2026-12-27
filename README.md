# Go Incident Harness

**Smart models, thin harness.**

A CLI that runs an LLM in a disposable Linux container for incident
investigation. The model uses the terminal, gathers evidence, and writes
a root cause analysis.

Run the harness on a dedicated Docker host with scoped credentials.
See [Security](docs/security.md) and [Operations](docs/operations.md) for setup.

## Terminal-Bench results

Two selected [Terminal-Bench 2.1](https://github.com/harbor-framework/terminal-bench-2-1/tree/12b7565679ce5006230b820666353673a133db93) tasks passed on December 25, 2026, using GLM 5.4 (`z-ai/glm-5.4`) via OpenRouter.

| Task | Baseline tests | Final tests | Official reward | Elapsed |
| --- | ---: | ---: | ---: | ---: |
| `custom-memory-heap-crash` | 5/6 | 6/6 | 1/1 | 8m 20s |
| `build-pmars` | 0/4 | 4/4 | 1/1 | 3m 01s |

**Result: 2/2 tasks passed.** The original published container images were graded separately. The model investigated in the harness and made its own changes; the official grader was supplied only after the model exited.

Tested harness commit: [`f265c64`](https://github.com/kmesiab/go-incident-harness/commit/f265c64c90ac2ff01e694c5e0b2181b8b2a1cef800de68b559be13044c9e64df). These are results for two selected tasks, not a full-suite score or a rerun of later revisions.

## Quick start

Requires Go 1.26.12+, Docker with a Linux daemon, and an approved Chat Completions
endpoint. Use a sandboxed development host first.

```sh
make build
make worker-image
cp harness.example.yaml harness.yaml
# Edit harness.yaml and provision an OpenRouter API key in OPENROUTER_API_KEY.
./bin/incident validate --config harness.yaml
./bin/incident run --config harness.yaml --task 'List available tools and identify any access gaps'
```

The model client defaults to OpenRouter at `https://openrouter.ai/api/v1/chat/completions`
and reads `OPENROUTER_API_KEY` from the host. To override either default,
set both `agent.endpoint` and `agent.api_key_env`. The example model ID
`openai/gpt-4.1-mini` selects a model through OpenRouter.

The worker starts with no repositories, credentials or network access.
Configure a diagnostics network and scoped identities for remote access.
Only repositories listed in YAML are checked out before the model runs.
Otherwise the model clones what it needs using Git.

- `sentinel: auto` runs commands as submitted; `prompt` asks for approval.
- `environment.user: root` permits package installation inside the container;
  `incident` (the default if omitted) runs as a nonroot user with a read-only root filesystem.
  Its workspace and /tmp have finite tmpfs quotas (512/128 MiB by default);
  operators can set `environment.workspace_scratch_mib` and
  `environment.tmp_scratch_mib` for this mode only.
- The operator sets the time, iteration and output limits. `limits.max_tokens`
  is an optional cumulative token cutoff; zero disables it. Set payment limits
  at the provider.
- Multiple shell calls run in order. After five seconds, a running command
  returns its process ID and job directory so the model can continue. The
  harness records completed output before removing its capture directory,
  then supplies the result and removal notice to the model.

## Run storage

The harness writes the run status, ordered events and final report to SQLite.
The model uses the current conversation in RAM. It does not query previous runs.

```yaml
storage:
  driver: sqlite
  path: ./data/runs.db
```

In existing v1 configurations, rename `memory:` to `storage:` and **keep the
same path** to retain access to prior runs. The old key remains supported.
Specify only one of the two keys.

Use the run ID printed by the CLI to retrieve the report or print the event log.

```sh
./bin/incident report --config harness.yaml --run-id RUN_ID
./bin/incident replay --config harness.yaml --run-id RUN_ID
```

## Development

Read [the engineering instructions](AGENTS.md) and [design contract](docs/design-contract.md) before changing code.

Existing configurations that reference the repository's old `AGENTS.md` runtime prompt must change `agent.instructions` to `./prompts/incident.md`. Custom instruction files are unchanged.

```sh
make test      # unit and local HTTP/SQLite tests
make check     # all Go lines <= 3000, package boundaries, format, vet, race, build, example configs
make verify    # check and real Docker integration
make integration # requires live Docker; fails if Docker unavailable
```

Docker integration tests exercise the real worker, Git checkout, native
package installation, shell commands and Playwright. The [Weird Earth
comparison](benchmarks/weird-earth/README.md) has separate model launch configs.

Build the optional enterprise image on Linux amd64:

```sh
make enterprise-inventory
# Builds incident-worker:enterprise; set environment.image accordingly.
```

Git is installed automatically if the selected image lacks it. Configure
extra packages in `environment.packages` using the selected distribution's
package names. Supported managers: APT, APK, DNF, microdnf, YUM, Zypper and
Pacman. Other images must already contain Git and the required tools.

The minimal image includes Git, GitHub CLI, AWS CLI, PostgreSQL client, Python,
curl, jq and ripgrep. The enterprise target adds Azure CLI, Terraform and
mongosh. The optional `make browser-image` target adds the upstream Playwright
and MCP CLIs; select `incident-worker:browser` and list the tools in YAML.
The Go harness does not orchestrate those tools. Pin the image digest for
repeatable runs.
