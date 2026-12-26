# Security

## Host and network

- Use a dedicated Linux host or VM and a patched Docker daemon. The worker
  shares the host kernel. Do not mount the Docker socket, host files, SSH
  agent, kubeconfig or cloud configuration directories into the worker.
- Pin worker images by digest. Scan their dependencies and review their source.
- Network access defaults to none. For remote diagnostics, configure a
  dedicated Docker network with external DNS and egress restrictions. A
  Docker network name is not an egress allowlist. Block access to cloud
  metadata and unrelated services.

## Credentials and data

- Use short-lived, scoped identities. Enforce read-only access through AWS IAM,
  Azure RBAC, GitHub permissions, database grants or the provider's own controls.
  Verify the actual identity in staging before using it in production.
- The worker can read credentials passed to it. Redaction does not prevent
  use of those credentials or all forms of disclosure. Use a scoped proxy or
  credential broker if direct exposure is unacceptable.
- Keep the model API key on the host. Select a model endpoint and retention
  policy suitable for the data being investigated.
- The harness redacts known credentials and common credential patterns before
  returning command results to the model or storing them. It is not a data
  loss prevention system. Nonsecret configured metadata, such as region and
  database hostname, remains visible. See
  `internal/config/credentials.go` for the supported mappings.
- Restrict access to the SQLite database and reports. Encrypt, back up and
  delete them according to your retention policy.

## Worker permissions

`environment.user: root` runs as root inside the disposable container with
normal Docker capabilities and no-new-privileges. It allows native package
installation when the network permits it.

`environment.user: incident` (the default if omitted) runs without root, with a read-only root
filesystem, dropped capabilities and bounded writable scratch space
(512 MiB workspace tmpfs and 128 MiB /tmp tmpfs by default). Only the
operator's explicit positive MiB settings in `environment.workspace_scratch_mib`
and `environment.tmp_scratch_mib` change these bounds. Root mode rejects
these nonroot-only settings and retains the host-managed container filesystem.

Neither mode changes permissions on external services. A model can follow
instructions found in logs or repositories; enforce access outside the model.
Sentinel auto mode runs commands as submitted. Prompt mode asks the operator
only when the complete original command can be shown unchanged. If redaction
changes the presentation or displaying the prompt fails, the command is denied
without asking the operator to approve hidden syntax.

## Recovery

If a credential is exposed, revoke it and inspect the affected systems.
Do not paste the credential into an issue. Preserve approved incident records.

If worker cleanup fails, locate containers by the investigation's run ID
and `incident.harness.run` Docker label. Verify ownership and remove only the
affected worker.
