# Terminal-Bench 4.1 runner

This directory runs `go-incident-harness` through Harbor, the official Terminal-Bench runner.

Harbor starts the published task environment, applies the task agent timeout, and grades with the task verifier. The adapter does not start a separate sample and does not set a shorter timeout.

## Settings

- Dataset: `terminal-bench/terminal-bench@4.1.0`, local checkout tag `v4.1.0`
- Model: whatever Harbor passes with `--model`, written into the harness config as `agent.model`. The adapter has no model of its own.
- Reasoning effort: `--agent-kwarg reasoning_effort=max` writes `agent.reasoning_effort: max`. Without it no reasoning setting is sent and the provider default applies. The leaderboard entry for DeepSeek V4.1 Flash 1214 (Claude Code, 56.97%) used `max`. The harness does not send the model's returned reasoning text back in later requests.
- Agent timeout: the task value, `28800` seconds. Harbor enforces it by cancelling the agent; the harness config gets the same `limits.timeout: 28800s`.
- `max_iterations: 100000`, because the harness requires a positive iteration limit. It is set high so the timeout ends the run first.
- `max_tokens: 0`, which disables the harness token cutoff
- `sentinel: auto`
- Prompt: `prompts/incident.md` from the harness commit being tested
- Published Harbor settings for Terminal-Bench 4.0 and 4.1 are on the unversioned dataset `terminal-bench/terminal-bench`: `n_samples: 5`, `timeout_multiplier: 1.0`, `retry.max_retries: 3`
- `terminal-bench/terminal-bench@4.1.0` has no `official-config.yaml`, so `--official-config` fails for that pinned version. The command below pins `@4.1.0` and sets the published timeout multiplier and retry count directly.

## How it runs

Harbor starts the task's `main` container on the task's own Docker Compose network. The adapter finds that container and writes `environment.container: <id>` into the harness config. The harness runs every command in that container with `docker exec`, and tells the model the container's real image, user, working directory and attached networks. Nothing is created, attached, renamed or removed. Harbor tears the container down and grades it with the task verifier after the agent returns.

Before starting the harness, the adapter fails the run if the Docker host filesystem has fewer than 100,000 free inodes or 5 GiB free, or if a task that allows internet cannot reach `pypi.org:443` from inside its container.

Exit handling:

- Harness exit 0 with `status=complete` or `status=incomplete`: the investigation finished (incomplete means it hit a harness limit). The agent returns and Harbor grades.
- Any other exit: the agent raises `NonZeroAgentExitCodeError`, with "failed before starting a run" when no run was recorded. Harbor's retry policy excludes that error, so a harness failure is reported, not rerun.
- Harbor cancels the agent (timeout or interrupt): the harness process group gets SIGTERM, then SIGKILL after 10 seconds, and is reaped before the cancellation finishes.

## Command

Build the harness from the commit under test, then from the repository root:

```bash
go build -o bin/incident ./cmd/incident
harbor run \
  -d terminal-bench/terminal-bench@4.1.0 \
  --agent benchmarks.terminal_bench.incident_agent:IncidentHarnessAgent \
  --model deepseek/deepseek-v4.1-flash-1214 \
  --agent-kwarg reasoning_effort=max \
  --env docker \
  --timeout-multiplier 1.0 \
  -r 3 \
  -k 5 \
  -n 2
```

`-n 2` is host concurrency only. It does not change task timeouts or grading.

A partial run for a general reading uses `-k 1` and excludes tasks whose published CPU, memory, or GPU request is above this host. That partial run is not the 5-sample suite score.

## Tests

With Harbor's Python, from the repository root:

```bash
INCIDENT_TEST_IMAGE=<local image with /bin/bash> python -m unittest benchmarks.terminal_bench.test_incident_agent
```

The integration test starts a container itself, points the real harness binary at it with a local fake model server, and checks that the command ran in that container and the container is still running afterward. Without `INCIDENT_TEST_IMAGE` it is skipped.

## Host networking

Harbor starts each task on its own Docker Compose network. On hosts where `iptables-legacy` has `FORWARD` policy `DROP` and Docker's rules only accept traffic from `docker0`, containers on Compose networks cannot reach the internet: DNS fails and outbound TCP times out. The adapter's preflight then stops the run with `container network preflight failed`.

To allow forwarding for Compose bridges on such a host:

```bash
sudo iptables-legacy -A DOCKER-USER -i br-+ -j ACCEPT
sudo iptables-legacy -A DOCKER-USER -o br-+ -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
```

These rules do not persist across reboots.
