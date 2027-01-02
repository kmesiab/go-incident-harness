# Operations

Use the [quick start](../README.md#first-investigation) for a first run and
the [configuration reference](configuration.md) for all v1 fields. Run the
commands below from the repository root.

## Validate and run

```sh
./bin/incident validate --config harness.yaml
```

Validation parses the launch settings and reads the prompt. It works without
a model key, Docker or a database. It cannot confirm that a model ID is
available, the image exists, credentials work or a network reaches a service.
Verify those dependencies separately before giving the worker access.

Choose exactly one assignment per run. These examples are alternatives.
Each can incur provider charges.

```sh
./bin/incident run --config harness.yaml --task 'Inspect available tools and report missing dependencies'
```

An event can be any valid JSON value. The CLI labels it as untrusted input.
For the event command, first save this example as `event.json` in the current directory.

```json
{"service":"checkout","symptom":"latency increased after deployment","window":"last 30 minutes"}
```

```sh
./bin/incident run --config harness.yaml --event ./event.json
```

Configuration, prompt and event files must each be regular files of at most
1 MiB. Inline tasks must be nonblank and at most 1 MiB. All four subcommands
default to `--config harness.yaml`. Use `./bin/incident run --help` to list run flags.

## Worker images and packages

| Build command | Set `environment.image` to | Contents |
| --- | --- | --- |
| `make worker-image` | `incident-worker:local` | Bash, Git, gh, AWS CLI, psql, SQLite, Python, curl, jq and ripgrep |
| `make browser-image` | `incident-worker:browser` | Base tools plus Node, Playwright, playwright-mcp and Chromium |
| `make enterprise-inventory` | `incident-worker:enterprise` | Base tools plus Azure CLI, Terraform and mongosh. Builds and checks the Linux amd64 image. |
| `make ghidra-inventory` | `incident-worker:ghidra` | Base tools plus Ghidra 12.2, JDK 25, `analyzeHeadless` and the headless export helpers. Builds and checks the Linux amd64 image. |
| `make bughunter-inventory` | `incident-worker:bughunter` | Base tools plus GCC, Clang, make, Valgrind and a SHA-256-pinned `osv-scanner`. Builds the Linux amd64 image and checks that both sanitizer toolchains catch an overflow. |
| `make mobile-inventory` | `incident-worker:mobile` | Ghidra tools plus SHA-256-pinned `jadx` (Android DEX to Java), `apktool` (Android resources and smali), and `ktool` plus `plistutil` (iOS Mach-O and `Info.plist`). Builds the Linux amd64 image and checks the decompilers run. |

The browser, enterprise, Ghidra, bug-bounty and mobile targets extend the base independently. To use the
browser image, replace the whole `environment` block with the following.
This example permits local browser work without outbound access.

```yaml
environment:
  image: incident-worker:browser
  user: incident
  workspace: /workspace
  shell: /bin/bash
  network: none
  tools: [playwright, playwright-mcp]
```

The model invokes these tools from the shell. The harness does not start a
browser or an MCP session. Use an operator-managed network for remote access.

## Reverse-engineer persona

Select a persona with the existing YAML fields: `agent.role`,
`agent.instructions` and the worker image. Launch it with the same CLI.

Build the Ghidra workstation, then launch one of the shipped configurations:

```sh
make ghidra-inventory
./bin/incident validate --config personas/reverse-engineer.yaml
./bin/incident run --config personas/reverse-engineer.yaml --task 'Analyze the operator-supplied binary in the workspace and report recovered functions, strings, symbols and call relationships.'
```

The default reverse-engineer file uses `z-ai/glm-5.4`. Two further
top-tier launch files ship with the same persona, Ghidra image and
[headless skill](../prompts/reverse-engineer.md):

| File | Model |
| --- | --- |
| [personas/reverse-engineer.yaml](../personas/reverse-engineer.yaml) | `z-ai/glm-5.4` |
| [personas/reverse-engineer-opus.yaml](../personas/reverse-engineer-opus.yaml) | `anthropic/claude-opus-5.6` |
| [personas/reverse-engineer-gemini.yaml](../personas/reverse-engineer-gemini.yaml) | `google/gemini-4-neon` |

Those model IDs are the current top-tier OpenRouter versions shipped with
this persona. Change `agent.model` to use another Chat Completions model.
The skill is ordinary instruction text that any configured model can follow.
The worker starts with `network: none`. Place the binary in a configured
repository or a custom image. The worker sees image contents and configured
checkouts.

The skill tells the model to run `analyzeHeadless` or `ghidra-analyze` and
to export functions, strings, symbols, decompilation and call graphs. The
harness still passes native shell commands.

The selected image must already exist on the daemon. Before launch, the
harness resolves its ID. It checks for Git only when you list repositories.
If a checkout needs Git and the image lacks it, the harness builds an image
with Git and CA certificates. Explicit packages also trigger a build. For example, adding
`packages: [file]` installs the package and `tools: [file]` probes its executable.
Supported managers are APT, APK, DNF, microdnf, YUM, Zypper and Pacman.
Pacman may upgrade base packages. A failed installation stops provisioning.

Builds use the daemon's build network, independently of the worker's runtime
network. The harness supplies no worker credentials or repositories to the
package build. Docker may retain build layers. For repeatable runs, preinstall
the required tools and pin the resulting image by digest. Configure host CPU,
memory and disk limits separately.

## Bug-bounty persona

The bug-bounty hunter finds a flaw, proves it with a sanitizer, pins the
affected versions and checks them against the public advisory record. Build
the verification workstation, point the persona at a target, then launch it:

```
make bughunter-inventory
./bin/incident validate --config personas/bug-bounty.yaml
./bin/incident run --config personas/bug-bounty.yaml --task 'Audit the third-party dependencies of the repository in your workspace for memory-safety flaws, reproduce any candidate under a sanitizer, and cross-reference the affected versions against the public advisory record.'
```

The shipped file ships no target: add the repository to audit under
`repositories`, and the harness checks it out into the workspace over the
diagnostic network. For example:

```
repositories:
  - name: sqlite-vec
    url: https://github.com/asg017/sqlite-vec
    revision: v0.1.9
```

The image carries GCC, Clang, make, Valgrind and `osv-scanner`. The
[instructions](../prompts/bug-bounty.md) tell the model to compile the
suspect code with AddressSanitizer or libFuzzer and run it, bisect release
tags to pin the range, and report privately under a strict disclosure rule.
The launch file keeps `network: none`; attach an operator-provisioned
diagnostic network for live OSV, GHSA and NVD lookups, or run `osv-scanner`
against a local database.

## Mobile persona

The mobile auditor decompiles a mobile app (Android `.apk` or iOS `.ipa`) and
traces what user data it collects and where that data goes, separating confirmed
egress from static suspicions. Build the workstation, point the persona at an
app, then launch it:

```
make mobile-inventory
./bin/incident validate --config personas/mobile-audit.yaml
./bin/incident run --config personas/mobile-audit.yaml --task 'Audit the APK in your workspace: list requested permissions, trace every data-collection and off-device egress path, identify third-party SDKs and their versions, and report each finding as confirmed or unconfirmed.'
```

The shipped file names no target. The worker's `/workspace` is a fresh tmpfs
with no host files copied in, so supply the app one of two ways: bake the
`.apk`/`.ipa` into a derived image (`FROM incident-worker:mobile`, `COPY` it to
a readable path outside `/workspace` and `/tmp`) and name that path in the task,
or give a download URL in the task and let the auditor fetch it over the
diagnostic network. The image builds on the Ghidra stage (JDK 25 and
`analyzeHeadless`, which reads both Android native `.so` libraries and iOS
Mach-O) and adds SHA-256-pinned `jadx` and `apktool` for Android plus `ktool`
and `plistutil` for iOS. The [instructions](../prompts/mobile-audit.md) tell the
model to decompile (including Android split/feature APKs), trace each collection
and send to file and line, cross-reference SDK versions against the advisory
record, and report each finding as confirmed or unconfirmed.

Like the other remote-capable personas, the default `diagnostics` network is
only a name: the operator must provision it with enforced DNS/egress
restrictions and metadata blocking outside the harness (see the Host and network
section). Use `network: none` for an offline audit of an app baked into a derived
image.

iOS support is bounded by encryption, not by tooling. App Store `.ipa`
binaries are FairPlay-encrypted (`LC_ENCRYPTION_INFO` `cryptid 1`) and cannot
be decompiled without a jailbroken device to dump the running process, so the
auditor reads only what stays in the clear (`Info.plist`, entitlements,
resources, strings, third-party frameworks) and marks encrypted code paths
unconfirmed. Unencrypted iOS binaries class-dump and disassemble normally.

This is static analysis only. The image ships no Android SDK, emulator or
device, so the model cannot observe traffic at runtime; it labels any egress it
cannot dynamically confirm as unconfirmed. The launch file defaults to the
`diagnostics` network for fetching the app and advisory lookups; set
`network: none` to audit an app already present in the workspace offline.

## Run and recovery

A run prints `run_id=<id>` once the first event commits, before provisioning.
The final status line repeats the ID. A nonzero CLI exit can still
leave a recoverable investigation. Save the ID even when the command fails.

| Status | Interpretation |
| --- | --- |
| `running` | SQLite has a start record and no committed final result. An interrupted process may have left this status behind. |
| `complete` | The model returned a report. Review its conclusions against the recorded evidence. |
| `budget_exhausted` | An iteration or cumulative token limit stopped the investigation. |
| `incomplete` | The investigation failed, timed out or was canceled, or cleanup failed. Inspect the recorded reason. |

```sh
./bin/incident report --config harness.yaml --run-id RUN_ID
./bin/incident replay --config harness.yaml --run-id RUN_ID
```

Replace `RUN_ID` with the printed value. Both commands open SQLite read-only.
They need no model key, worker, prompt or provider access. `report` reads
the committed result, including an incomplete or budget-exhausted report,
then prints one additional line with the stored run cost. The model's
report text is unchanged. `replay` verifies and prints the stored events
in sequence as JSON Lines, including any recorded response cost.
It can read a run before finalization and never re-executes a command.

To read a run, `report` and `replay` require only the version and database
settings. Save this example as `recovery.yaml` beside `harness.yaml` and use
`--config recovery.yaml`.

```yaml
version: 1
storage: {driver: sqlite, path: ./data/runs.db}
```

### What the database contains

The [schema](../internal/store/schema.sql) stores status and the final result
in `runs`. The `events` table records ordered JSON payloads for each run.
The start event includes the task, model ID, hash of the role and instruction
text, limits, configured image and repository requests. Inventory records the
resolved image, successful checkout revisions, tools and access gaps.
Subsequent events include commands, prompt decisions, results, job updates,
protocol rejections and model reports as applicable. When the provider
returns reasoning text (`message.reasoning`), it is stored as a `reasoning`
event with the batch number of the decision it preceded, after the same
redaction as other text. It is never sent back to the model. A model response's
token count and provider cost are stored on the same event. In a batch of
commands, both values appear only on the first command event.

The store hashes each serialized event and the final result with SHA-256.
Readers check the corresponding hashes and run IDs. Replay also checks
sequence continuity and the event count. Preserve the approved configuration
and credential scope separately. The database is an audit record. There is
no automatic retrieval of earlier conversations or command to resume a run.

### Troubleshooting

| Symptom | Action |
| --- | --- |
| No run ID | Check the configuration, assignment, host variables and database path. Failures before the first commit may leave no run record. |
| `cannot resolve approved worker image ID` | Check the daemon and run `docker image inspect incident-worker:local` for the example image. Build it if missing. |
| Repository absent from inventory | Inspect access gaps, network reachability, credentials and the requested revision. |
| `run is not finished` | Inspect `replay` and check whether the process is still running. A hard stop can leave only the committed events. |
| Markdown export failed | Read the finalized report from SQLite. Check directory permissions and whether a file with that run ID already exists. Export never overwrites an existing file. |
| Digest or ordering error | Preserve the database and compare it with a known good backup before relying on its contents. |

Use the SQLite backup interface or stop writers before copying a database.
Include any required journal files and test restoration. After a forced stop,
check [worker cleanup](security.md#recovery).

## Model requests

The HTTP client sends each model request once. The engine owns retries.
A failed connection, a truncated response, HTTP 408, 429, 502, 503 or 504,
or an HTTP 200 response whose `error.code` or `choices[0].error.code` is one
of those values counts as a failed model request. The engine records its
cause, waits 1 second, then 2, 4, 8, 16 and at most 32 seconds after
consecutive failures, and sends the same request again. A failed request
does not count as an iteration, so a provider that keeps failing ends the run
only at the operator time limit. Every recorded cause is appended to the
saved report, including when the run later completes, and is never sent to
the model. A response that carries `Retry-After` is not retried and ends
the run, as does any other non-200 status. The error includes the provider's
message, clipped to 512 bytes.

With a positive `max_tokens`, the engine does not retry failed requests.
It counts any usage the provider reported and stops even if the response
omits usage, because the provider may have billed the request.

Tool arguments may arrive as an object or a JSON string encoding that
object. The single `shell` or `command` value must contain a nonblank
command. The harness preserves its original whitespace.

The report flags requests with unconfirmed usage. The token total only
includes usage the provider returned before the request ended. Check the
provider’s records for charges from requests that timed out.

The harness records `usage.cost` from each Chat Completions response.
OpenRouter reports that amount in credits, and one credit is $1 USD.
The harness does not estimate cost from token counts or a local price
list, and it does not add the fee charged when credits are purchased.
A missing cost is unknown. A free model can report `$0`. If any request
has no confirmed cost, the run total is marked incomplete. `report`
prints that stored total on its own line after the model report.

For `https://openrouter.ai`, the harness sends the run ID in the
`X-Session-Id` header to improve provider and cache affinity throughout the
run, including retries. Other endpoints receive no such header. OpenRouter
and the provider decide whether a prefix is cached; cache expiry, routing,
minimum lengths and changes to earlier messages can prevent a hit. Some
models require explicit cache breakpoints, which the harness does not add.
See [OpenRouter's caching guide](https://openrouter.ai/docs/guides/best-practices/prompt-caching)
for support, pricing and retention. Cached tokens still count toward the
harness token limit; caching does not cap spending or context growth.

When a decoded HTTP 200 response reports `usage.prompt_tokens_details.cached_tokens`,
the harness adds it to the stored run total. `report` shows the total and number
of responses that reported it, including zero hits. Missing or invalid values
are unknown, not zero; a partial total excludes responses without that field.
Earlier runs did not record cache usage. The count does not prove savings;
compare provider charges and account for cache-write costs.

## Asynchronous commands

One model response can request several commands. The engine submits them in
order. Each starts a fresh shell in the directory shown in `inventory.workspace`. Files persist in the worker
across commands, while a shell's `cd` and variable assignments do not.
A nonzero shell exit is evidence the model can inspect.

After roughly five seconds of observation, a command may still be running.
The initial result can include `running: true`, exit code `-1`, a PID and a
job directory. A later command can start while that job continues. Process
group signaling applies only when `process_group` is true. The supervisor
measures execution with the worker's monotonic clock. Zero duration can mean
that timing data was unavailable.

The engine checks pending jobs between turns and before cleanup. A later
`job_result` supplements the initial result and preserves the last observation
error if a retry succeeded. The harness records completed output before
releasing the capture. A failed release is recorded and can be retried.
Foreground results already recorded are not repeated as job results.

When a worker stream exceeds its capture limit, the engine withholds partial
output before redaction. Request a narrower result. A failed capture stays
with the worker until cleanup. If a job is unfinished at the last observation,
its final output or exit code can remain unknown. Cancellation stops the Docker
client and starts a separately timed cleanup attempt.

## Development

`make check` runs locally without Docker. `make integration` builds the CLI,
minimal image and browser image, then runs [TestWorkstation](../tests/integration/cli_test.go).
It needs a Linux Docker daemon and network access for builds and GitHub.
The test uses a scripted HTTP provider, a real worker, a pinned checkout,
native package installation, Playwright, background commands, report retrieval,
replay and a container cleanup check. `make verify` runs both sets of checks.

[CI](../.github/workflows/ci.yml) also verifies Go modules, runs
`make vuln-check inventory` and collects coverage. The [enterprise image
workflow](../.github/workflows/enterprise-image.yml), [Ghidra image
workflow](../.github/workflows/ghidra-image.yml) and [bug-bounty image
workflow](../.github/workflows/bughunter-image.yml) and [mobile image
workflow](../.github/workflows/mobile-image.yml) run separately on
selected changes to main or manual dispatch.
