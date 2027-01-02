# Security

## Host and network

Run the CLI and Docker daemon on a dedicated Linux host or VM. The worker
shares the host kernel. Review image sources and dependencies, pin approved
images and keep the daemon patched. Never mount the Docker socket, host
configuration, SSH agent or cloud credential directories into the worker.

| Boundary | Data and access |
| --- | --- |
| CLI host | Reads the prompt and assignment, resolves credentials, calls the configured model endpoint, controls Docker and writes SQLite and Markdown. |
| Docker build | Can reach package repositories through the daemon's build network. Build layers may persist. |
| Worker | Sees the configured environment, image contents, working files, command output and accessible network services. |
| Model provider | Receives instructions, task, inventory, command history and available results after harness redaction. Review the provider's data handling and retention terms. |

OpenRouter also receives the run ID as a session-affinity header. Provider
prompt caching can retain portions of model input; review the provider's
cache retention and privacy terms before sending sensitive data.

`environment.network: none` isolates runtime networking. The CLI can still
reach OpenRouter and builds can still download packages. For remote work,
provision a dedicated Docker network and enforce DNS and egress restrictions
outside the harness. Block access to metadata services and unrelated systems.
Selecting a network name alone does not enforce destination restrictions.

The optional Ghidra image adds a local analyzer for binaries the operator
supplies. Treat those binaries and Ghidra's output as untrusted. The
reverse-engineer launch files keep `network: none`. The worker sees image
contents and configured checkouts. Review whether a sample should run
before approving commands.

The optional bug-bounty image adds compilers, sanitizers and a pinned
`osv-scanner` so the worker can reproduce a candidate flaw at runtime. Treat
the audited source and every reproducer as untrusted. The bug-bounty launch
file keeps `network: none`; attach an operator-provisioned diagnostic
network only when live advisory lookups are needed, and scope its
destinations as above.

The optional mobile image adds Android decompilers (`jadx`, `apktool`) and iOS
Mach-O tools (`ktool`, `plistutil`) on top of the Ghidra stage. Treat the
audited app, its resources and all decompiled output as untrusted. Unlike the
reverse-engineer and bug-bounty launch files, the mobile launch file defaults to
`network: diagnostics` so the auditor can fetch the target app and advisory
data; that network is only a name, so provision it with enforced DNS/egress
restrictions and metadata blocking as above, or use `network: none` for an
offline audit of an app baked into a derived image.

## Worker permissions

The example explicitly selects `root` and `sentinel: auto`. Review both before
using it with real data.

| User | Runtime permissions |
| --- | --- |
| `incident` (default when omitted) | UID/GID 10001, read-only root filesystem, all capabilities dropped, writable tmpfs at `/workspace` and `/tmp` with [finite quotas](configuration.md#worker). Changing the working directory leaves these mounts in place. Image files under either mount are hidden. |
| `root` | UID/GID 0 inside the container, writable container filesystem and normal Docker capabilities. The operator manages storage limits. |

Both modes use `no-new-privileges`. Local writes, package installation and
remote access depend on the selected mode and network. The required
`permissions.mode: read-only` setting expresses the operator's intent.
Enforce read-only access through provider permissions and database grants.
Verify the effective identity in staging before use.

Sentinel applies to model commands. Automatic mode requires no confirmation.
In prompt mode the CLI displays the command and directory and accepts
`y` or `yes`. If redaction changes the displayed command or the prompt
cannot be written, execution is denied. The result records exit code 126
for a denied command. Provisioning and repository checkout occur before
command approval. Treat repository contents, logs and tool output as
untrusted input even with approval enabled.

## Credentials and data

Use short-lived, scoped identities. The [credential mappings](configuration.md#credentials)
select host variables to supply to the worker. Worker processes can use and
print their values. The model API key belongs on the host. Do not put secret
values in YAML, command-line arguments, prompts, repository URLs or issues.

The [redactor](../internal/engine/redaction.go) masks registered values and
common credential patterns in model input and stored evidence. Some metadata,
including hostnames and regions, remains visible by design. A transformed
value or unfamiliar format can escape detection. Redaction cannot prevent
a command from using the worker's permissions or sending data over its network.

Keep SQLite and report directories private. The store rejects a database
parent path that resolves through symlinks or allows group or other writes.
The database and existing journal files must be private regular files.
Use mode `0700` for directories and `0600` for files. The Markdown export
requires a private directory and refuses an existing destination.
Record hashes help identify corruption. Anyone able to rewrite the database
can also rewrite its hashes. Apply separate access, backup, encryption and
retention controls to the records and any copies.

## Recovery

Cancel an investigation that exceeds its approved scope. Check the host for
remaining containers using the saved run ID.

```sh
docker ps -a --filter 'label=incident.harness.run=RUN_ID'
```

Replace `RUN_ID` before running the command. Verify ownership before removing
any remaining container. Revoke temporary credentials and review the
[stored events](operations.md#run-and-recovery). If a credential was exposed,
revoke it immediately, inspect the affected systems and preserve approved
incident records.
