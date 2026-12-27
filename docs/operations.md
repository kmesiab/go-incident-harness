# Operations

## Setup

- Install Go and Docker on a dedicated Linux host.
- Build the worker image and pin its digest.
- Set `agent.model` to an OpenRouter model ID and set `OPENROUTER_API_KEY`
  on the host. Leave `agent.endpoint` and `agent.api_key_env` unset for OpenRouter.
- When migrating a configuration that relied on the old OpenAI defaults,
  set both fields explicitly to keep using that provider. A custom endpoint
  requires its own explicit key variable, and a custom variable requires
  an explicit endpoint.
- Configure repositories, network and scoped credentials as required.
- Restrict access to the report and SQLite directories.

Run `incident validate --config harness.yaml` before a run. Validate the
actual provider credentials and network access in staging. Configuration
validation does not contact external services. The Chat Completions adapter
rejects a provider response larger than 2 MiB without retrying it.

## Credentials

Map provider variable names to host environment variables. Do not put
credential values in YAML.

```yaml
credentials:
  aws:
    env:
      AWS_ACCESS_KEY_ID: INCIDENT_AWS_ACCESS_KEY_ID
      AWS_SECRET_ACCESS_KEY: INCIDENT_AWS_SECRET_ACCESS_KEY
      AWS_SESSION_TOKEN: INCIDENT_AWS_SESSION_TOKEN
```

Supported providers include AWS, Azure, GitHub, MongoDB, Twilio and PostgreSQL.
See `internal/config/config.go` for accepted variable names. The harness
does not obtain, renew or revoke these credentials.

For GitHub HTTPS clones, the worker uses its GitHub CLI credential helper
when a GitHub token is configured. Configure another approved authentication
method for other private repositories. Do not embed credentials in Git URLs.

## Worker configuration

Git is installed automatically when absent from the chosen image. The image
must provide `/bin/sh` and the configured runtime shell. Set
`environment.shell: /bin/sh` for images without Bash.

Specify additional package names in YAML:

```yaml
environment:
  image: incident-worker:local
  packages: [file]
  tools: [file]
```

`packages` installs packages into a derived image before the run. Supported
managers: APT, APK, DNF, microdnf, YUM, Zypper and Pacman. Pacman may upgrade
base packages. A missing package or unsupported manager fails provisioning.
The package build uses the daemon's build network and does not receive
worker credentials or repository contents.

`tools` probes executable availability; package and executable names need
not match. Do not list Git just to make it available.

The worker uses the resolved image ID. The Docker build cache may retain
layers. Package versions may change between builds; pin an approved image
digest to reproduce a run. Configure CPU, memory and disk limits at the Docker
host.

Only repositories listed in `repositories` are checked out automatically,
at their configured revisions. The model uses Git for other repositories.
Remote clones require a network configuration.

## Sentinel and optional terminal tools

`sentinel: auto` runs each command as submitted. `sentinel: prompt` asks
before execution. The model installs packages with the native package manager
when its user and network allow it.

For browser investigations, explicitly build the optional browser workstation:

```sh
make browser-image
```

```yaml
environment:
  image: incident-worker:browser
  tools: [playwright, playwright-mcp]
```

The image contains the locked upstream Playwright and Microsoft MCP executables
and baked Chromium. Use their ordinary CLI help (`playwright --help` and
`playwright-mcp --help`) from the terminal; the harness neither starts a browser
server nor implements a browser protocol. The minimal and enterprise images do
not require Node or Chromium. Keep any optional browser process inside the
worker, use only its configured network, and retain Docker isolation controls.

## Run and recovery

`storage.path` points to the SQLite database. Relative paths resolve from
the YAML file's directory. Both `report` and `replay` open it read-only.
Replay prints recorded events in order without executing commands again.

For an existing database at `./data/memory.db`, this is a complete recovery
configuration when saved beside the original YAML file.

```yaml
version: 1
storage: {driver: sqlite, path: ./data/memory.db}
```

Version 1 also accepts the legacy `memory` key. Use one key per configuration.
No file rename or schema migration is needed. Changing the path to the new
example's `./data/runs.db` would point the harness at a different database.

The started event records the model, operator-instruction hash, configured
limits, image and repository intents. Inventory records the resolved image
ID and repository commits. Record the config and credential scope separately. Review the RCA against the recorded evidence before applying a fix
through your normal change process.

```sh
./bin/incident report --config harness.yaml --run-id RUN_ID
./bin/incident replay --config harness.yaml --run-id RUN_ID
```

Cancel the run if it exceeds its permissions or budget. Do not widen
credentials to make an investigation succeed; start a new approved run.
Verify worker cleanup and revoke temporary credentials after use.

Back up SQLite with its backup interface or stop writers before copying.
A database file copied without its WAL may be incomplete. Test restoration.
If a process is killed, use the run ID and Docker labels to identify
and remove any remaining worker.

## Development

```sh
make check
make integration
make enterprise-inventory
```

The integration suite runs real Docker containers, Git checkout, native
package installation and Playwright. It does not run a live model.

## Asynchronous commands

While a command is running, its job directory contains status information.
A detached worker supervisor executes the requested shell as a foreground
child so it retains normal SIGINT, SIGQUIT and SIGTERM dispositions.
Signals apply to the issued process (or its process group when indicated);
programs that install their own handlers may behave differently.
The harness collects completed captures between model turns, records their
redacted output and exit status in SQLite, then removes the capture directory.
The model receives the final result and a removal notice. Failed removal is
recorded and retried; unfinished jobs receive a final observation before worker
cleanup. A definitive capture failure is reported as unavailable output as
soon as its exit status is known; the failed capture stays with the worker
until cleanup. The supervisor measures execution duration using the
worker’s monotonic clock, from command start to exit, separately from
observation and capture collection. Missing clock data is reported as unknown
(zero), rather than substituting time spent collecting.
Cancellation stops the Docker exec client; the run owner collects
available captures with a fresh, bounded context before removing the worker.
If output or exit status remains unknown, the record reports that explicitly.
Foreground completed captures are removed only after the initial result is
durable; already-recorded output is not published again as a job result.
Each stream is bounded; running jobs still consume worker scratch. Background
captures within an executing batch may occupy scratch until the next model
turn. The nonroot workstation uses 512 MiB of workspace tmpfs and
128 MiB of /tmp tmpfs by default. The operator can set
`environment.workspace_scratch_mib` and `environment.tmp_scratch_mib`
independently to positive whole MiB values representable as signed 64-bit
byte counts. These remain finite tmpfs quotas, not unlimited scratch; select
sizes compatible with the Docker host's memory and disk limits. Root mode
uses the operator-managed container filesystem and rejects explicit scratch
quota settings. The operator controls additional Docker host resource limits.
