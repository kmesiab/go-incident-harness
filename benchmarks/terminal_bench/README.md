# Terminal-Bench 4.1 runner

This directory runs `go-incident-harness` through Harbor, the official Terminal-Bench runner.

Harbor starts the published task environment, applies the task agent timeout, and grades with the task verifier. The adapter does not start a separate sample and does not set a shorter timeout.

## Settings

- Dataset: `terminal-bench/terminal-bench@4.1.0`, local checkout tag `v4.1.0`
- Model: `deepseek/deepseek-v4.1-flash-1214`
- Reasoning effort: `max`, written into the harness config as `agent.reasoning_effort: max`. This matches the leaderboard entry for this model (Claude Code, reasoning effort max, 56.97%). The harness does not send the model's returned reasoning text back in later requests.
- Agent timeout: the task value, `28800` seconds, written into the harness config as `limits.timeout: 28800s`
- `max_iterations: 100000`, because the harness requires a positive iteration limit. It is set high so the official timeout ends the run first.
- `max_tokens: 0`, which disables the harness token cutoff
- `sentinel: auto`
- Prompt: `prompts/incident.md` from the harness commit being tested
- Published Harbor settings for Terminal-Bench 4.0 and 4.1 are on the unversioned dataset `terminal-bench/terminal-bench`: `n_samples: 5`, `timeout_multiplier: 1.0`, `retry.max_retries: 3`
- `terminal-bench/terminal-bench@4.1.0` has no `official-config.yaml`, so `--official-config` fails for that pinned version. The command below pins `@4.1.0` and sets the published timeout multiplier and retry count directly.
- Harness config `network: public` when the task allows internet, and `network: none` when it does not. The harness copies that name into the inventory text the model sees. For `public`, the adapter creates a Docker network named `public` if it is missing, because the harness rejects the names `bridge`, `host`, and `default`. The shim does not attach the task container to that network. The task container keeps the network Harbor started.
- Before starting the harness, the adapter fails the run if the Docker host filesystem has fewer than 100,000 free inodes or 5 GiB free, or if a task that allows internet cannot reach `pypi.org:443` from inside its container.

The Docker shim in this directory redirects the harness worker onto the container Harbor already started. It does not change the task instruction.

## Command

Build the harness from the commit under test, then from the repository root:

```bash
harbor run \
  -d terminal-bench/terminal-bench@4.1.0 \
  --agent benchmarks.terminal_bench.incident_agent:IncidentHarnessAgent \
  --model deepseek/deepseek-v4.1-flash-1214 \
  --env docker \
  --timeout-multiplier 1.0 \
  -r 3 \
  -k 5 \
  -n 2
```

`-n 2` is host concurrency only. It does not change task timeouts or grading.

A partial run for a general reading uses `-k 1` and excludes tasks whose published CPU, memory, or GPU request is above this host. That partial run is not the 5-sample suite score.

## Host networking

Harbor starts each task on its own Docker Compose network. On hosts where `iptables-legacy` has `FORWARD` policy `DROP` and Docker's rules only accept traffic from `docker0`, containers on Compose networks cannot reach the internet: DNS fails and outbound TCP times out. The adapter's preflight then stops the run with `container network preflight failed`.

To allow forwarding for Compose bridges on such a host:

```bash
sudo iptables-legacy -A DOCKER-USER -i br-+ -j ACCEPT
sudo iptables-legacy -A DOCKER-USER -o br-+ -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
```

These rules do not persist across reboots.
