# Configuration reference

Start with [harness.example.yaml](../harness.example.yaml). A launch file is
one YAML document with `version: 1`. Unknown fields fail launch validation.
Paths for instructions, SQLite and report export resolve relative to the YAML
file. The CLI resolves `--config` and `--event` from the caller's directory.

## Model and instructions

| Field | Behavior |
| --- | --- |
| `agent.model` | Required provider model ID. The example selects `openai/gpt-4.1-mini` through OpenRouter. |
| `agent.role` | Defaults to `Senior DevOps Engineer`. The CLI prepends the role to the instructions. Set this to launch another persona, such as `Reverse Engineer`. |
| `agent.instructions` | Required path to a nonempty prompt. The example uses [prompts/incident.md](../prompts/incident.md). The reverse-engineer persona uses [prompts/reverse-engineer.md](../prompts/reverse-engineer.md). |
| `agent.endpoint` | Defaults to `https://openrouter.ai/api/v1/chat/completions`. Supply the full Chat Completions URL. |
| `agent.api_key_env` | Name of the host variable holding the model key. Defaults to `OPENROUTER_API_KEY`. |
| `agent.allow_loopback_http` | Defaults to false. Setting true permits HTTP for a literal loopback IP, as used by the integration test. |
| `agent.reasoning_effort` | Optional. Sent to the provider as `reasoning.effort`, for example `max`. Empty sends no reasoning setting, so the provider default applies. The provider rejects unsupported values. |

For a custom provider, specify both the endpoint and the key variable.
Use HTTPS with a path and no embedded credentials, query or fragment.
The provider must support native tool calls. The host sends requests to
the configured endpoint. HTTPS can use the host's proxy settings. The client
rejects redirects and responses larger than 2 MiB.

## Worker

| Field | Behavior |
| --- | --- |
| `environment.image` | Required local Docker image reference. The worker resolves the image ID before use. Images declaring persistent volumes are rejected. |
| `environment.user` | Omitted selects `incident` (UID and GID 10001). The example specifies `root` (UID and GID 0). |
| `environment.workspace` | Optional absolute path for commands and checkouts. Defaults to the image’s `WORKDIR`, then `/workspace` if unset. |
| `environment.shell` | Required. Choose `/bin/bash` or `/bin/sh`. The image must also provide `/bin/sh` for provisioning. |
| `environment.container` | Optional. Name or ID of an existing running container that something else created and will remove, such as a benchmark runner. Commands run in it with `docker exec` as its configured user. The harness reads the image, working directory, user and attached networks from `docker inspect` and shows them to the model; it never starts, reconfigures, stops or removes the container, and processes the model leaves running stay running. `image`, `user`, `workspace`, `network`, `packages`, scratch quotas, `repositories` and `credentials` cannot be set with it. |
| `environment.network` | Defaults to `none`. Remote access requires an existing operator-managed Docker network. The names `host`, `bridge` and `default` are rejected. |
| `environment.workspace_scratch_mib` | Size of the nonroot `/workspace` tmpfs. Defaults to 512 MiB. |
| `environment.tmp_scratch_mib` | Nonroot `/tmp` tmpfs size. Defaults to 128 MiB. |
| `environment.packages` | Optional unique native package names installed before launch. |
| `environment.tools` | Optional unique executable names to probe with `command -v`. Missing tools appear as `unavailable` in the inventory. |

Scratch sizes must be positive whole MiB values representable as signed
64-bit byte counts. Omit both in root mode. See [worker images and packages](operations.md#worker-images-and-packages)
for installation and resource requirements.

## Repositories

Only entries in `repositories` trigger automatic checkout. Give each entry a
unique name and supply a URL. Multiple entries can use the same URL. This
example requires a worker network that can reach GitHub.

```yaml
repositories:
  - name: app
    url: https://github.com/kmesiab/weird-earth
    revision: b3b45cc34077fb0e93f64ac7561fccc4d0ab9918a5be2e89798dd6e6ac645b40
    description: Dashboard source
```

The harness clones into `app` under the working directory. That directory must be writable. Omit `revision` to keep the cloned
HEAD. Otherwise the worker resolves the requested revision, checks it out
detached and verifies the resulting commit. The inventory includes successful
commit IDs and optional descriptions. Check the access gaps for failed
checkouts. A URL mentioned only in a task leaves cloning to the model.

Use credential-free HTTPS URLs or absolute `file:///` URLs to paths already
inside the worker. A local URL does not mount a host directory.

## Credentials

Each mapping names a worker variable on the left and a host variable on the
right. The CLI resolves values at run time. Supply only the entries needed
by the investigation.

```yaml
credentials:
  aws:
    env:
      AWS_REGION: INCIDENT_AWS_REGION
      AWS_ACCESS_KEY_ID: INCIDENT_AWS_ACCESS_KEY_ID
      AWS_SECRET_ACCESS_KEY: INCIDENT_AWS_SECRET_ACCESS_KEY
      AWS_SESSION_TOKEN: INCIDENT_AWS_SESSION_TOKEN
```

The [loader](../internal/config/config.go) accepts the following destinations.
Treat the metadata column as visible to the model and in stored records.
The worker can read values in both columns.

| Profile | Metadata | Values registered for redaction |
| --- | --- | --- |
| `aws` | `AWS_REGION`, `AWS_DEFAULT_REGION` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` |
| `azure` | `AZURE_STORAGE_ACCOUNT`, `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `ARM_CLIENT_ID`, `ARM_TENANT_ID`, `ARM_SUBSCRIPTION_ID` | `AZURE_STORAGE_KEY`, `AZURE_STORAGE_SAS_TOKEN`, `AZURE_CLIENT_SECRET`, `ARM_CLIENT_SECRET` |
| `github` | None | `GH_TOKEN`, `GITHUB_TOKEN` |
| `mongodb` | `MONGODB_USERNAME` | `MONGODB_URI`, `MONGODB_PASSWORD` |
| `twilio` | `TWILIO_ACCOUNT_SID` | `TWILIO_API_KEY`, `TWILIO_API_SECRET`, `TWILIO_AUTH_TOKEN` |
| `postgres` | `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGSSLMODE` | `PGPASSWORD` |

Use uppercase host variable names with digits or underscores and no leading
digit. Values must be nonempty and single-line. The selected model key
variable, `OPENROUTER_API_KEY` and `OPENAI_API_KEY` are reserved for the host.
Mapping either GitHub token requires `gh` at worker startup, even with no
repositories listed. Git uses it as the credential helper for GitHub HTTPS.
Operators issue, renew and revoke credentials outside the harness.

## Authorization and limits

| Field | Behavior |
| --- | --- |
| `permissions.mode` | Required value `read-only`. Enforce the actual permissions at each external service. |
| `sentinel` | Defaults to `auto`. Choose `prompt` to review each model command before execution. |
| `limits.timeout` | Required positive Go duration such as `10m`. Includes worker provisioning and investigation. Cleanup has separate deadlines. |
| `limits.max_iterations` | Required positive number of model turns. One turn can request multiple commands. |
| `limits.max_tokens` | Optional cumulative provider token cutoff. Omitted or zero disables it. A positive limit requires positive usage on each response. |
| `limits.max_output_bytes` | Combined model-facing stdout and stderr budget per result. Omitted or zero selects 262,144 bytes. Negative values are invalid. |

Token usage arrives **after** a request. A response can exceed the remaining
budget and incur charges even when its commands are rejected. Set a separate
spending limit at the provider. The harness records the provider's reported
cost; it does not enforce a dollar spending limit.

## Storage and output

Use `storage.driver: sqlite` and set `storage.path` to a database filename.
Set `output.format` to `markdown` and `output.directory` to a private directory.
The [recovery guide](operations.md#run-and-recovery) explains how to read an
existing database without the original launch settings.
