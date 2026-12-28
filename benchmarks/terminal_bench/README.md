# Terminal-Bench 4.1 runner

This directory runs `go-incident-harness` through Harbor, the official Terminal-Bench runner.

Harbor starts the published task environment, applies the task agent timeout, and grades with the task verifier. The adapter does not start a separate sample and does not set a shorter timeout.

## Settings

- Dataset: `terminal-bench/terminal-bench@4.1.0`, local checkout tag `v4.1.0`
- Model: `deepseek/deepseek-v4.1-flash-1214`
- Agent timeout: the task value, `28800` seconds, written into the harness config as `limits.timeout: 28800s`
- `max_iterations: 100000`, because the harness requires a positive iteration limit. It is set high so the official timeout ends the run first.
- `max_tokens: 0`, which disables the harness token cutoff
- `sentinel: auto`
- Prompt: `prompts/incident.md` from the harness commit being tested
- Official Harbor config for this dataset: `n_samples: 5`, `timeout_multiplier: 1.0`, `retry.max_retries: 3`

The Docker shim in this directory redirects the harness worker onto the container Harbor already started. It does not change the task instruction.

## Command

Build the harness from the commit under test, then:

```bash
harbor run \
  -d terminal-bench/terminal-bench@4.1.0 \
  --agent benchmarks.terminal_bench.incident_agent:IncidentHarnessAgent \
  --model deepseek/deepseek-v4.1-flash-1214 \
  --official-config \
  --env docker \
  -n 2
```

`-n 2` is host concurrency only. It does not change task timeouts or grading.
