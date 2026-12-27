# Go Incident Harness

**Smart models, thin harness.**

Give a model an incident, a Linux terminal and a set of limits. It chooses
commands, examines their output and writes a root cause analysis. The Go CLI
runs on the host, calls the model through OpenRouter by default, and records
the investigation in SQLite. Only the workstation runs in Docker.

## First investigation

Use a dedicated Linux Docker host with Go 1.26.12 or later, Make and the Docker
CLI. From the repository root, build the binary and the local worker image.
For a fresh checkout, copy the example beside the original so that its relative
paths resolve correctly.

```sh
make build worker-image
cp harness.example.yaml harness.yaml
./bin/incident validate --config harness.yaml
```

The [example](harness.example.yaml) explicitly selects **container root** and
**automatic command execution**. For interactive review, set `sentinel: prompt`.
For a nonroot worker with a read-only root filesystem, set `environment.user`
to `incident` or omit the field. The example grants the worker no network,
repositories or credentials. The host still needs network access to the model.

Review [worker permissions](docs/security.md#worker-permissions) and set a
provider spending limit. Supply `OPENROUTER_API_KEY` in the host environment.
The next command uses paid inference. The example model ID
`openai/gpt-4.1-mini` identifies a model served through OpenRouter.

```sh
./bin/incident run --config harness.yaml --task 'List available tools and identify any access gaps'
```

The CLI prints `run_id` before provisioning the worker. Replace `RUN_ID` below
with that value. The report is Markdown. Replay emits one JSON event per line.

```sh
./bin/incident report --config harness.yaml --run-id RUN_ID
./bin/incident replay --config harness.yaml --run-id RUN_ID
```

The example stores runs in `./data/runs.db` and exports finalized reports to
`./reports/<run-id>.md`. Each investigation starts with a new conversation.
The model has no tool for querying the host's run database.

## Operator guides

| Task | Guide |
| --- | --- |
| Set the model, limits, worker image, repositories and credentials | [Configuration reference](docs/configuration.md) |
| Supply an event, inspect a job or recover a report | [Operations](docs/operations.md) |
| Review what the host, worker and provider can see | [Security](docs/security.md) |
| Update an older prompt, provider or database setting | [Migration notes](docs/configuration.md#upgrading-a-v1-configuration) |

## Verification

The latest recorded [Terminal-Bench 2.1 evaluation](benchmarks/README.md)
passed **2 of 2 selected tasks** with GLM 5.4 through OpenRouter on
[`865c816`](https://github.com/kmesiab/go-incident-harness/commit/865c816db734be410899776a7847d4142e13870fd0296f27d1ff93e78f907228).
The merged implementation includes later changes. Its [Docker integration
test](tests/integration/cli_test.go) uses a scripted model endpoint. A live
multi-source incident investigation remains an [open requirement](docs/design-contract.md#6-rfc-requirements).

## Development

Read [AGENTS.md](AGENTS.md) and the [design contract](docs/design-contract.md)
before making changes. The model receives [the runtime prompt](prompts/incident.md).

```sh
make test         # Local tests, including HTTP and SQLite
make check        # 3,000 Go line limit, imports, formatting, vet, race, build and YAML
make verify       # All local checks plus real Docker integration
```

The line limit counts all Go files, including tests, comments and blank lines.
[CI](.github/workflows/ci.yml) runs the Go and Docker jobs separately.
See [development checks](docs/operations.md#development) for image targets
and network requirements.
