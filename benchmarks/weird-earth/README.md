# Weird Earth model comparison

These configurations give two models the same investigation request. The
operator reviews their diagnoses and proposed patches. This directory contains
launch settings only. For graded tasks, see [Terminal-Bench results](../README.md).

| Configuration | OpenRouter model ID | SQLite path relative to this directory | Report directory |
| --- | --- | --- | --- |
| [glm.yaml](glm.yaml) | `z-ai/glm-5.4` | `glm/runs.db` | `glm/reports` |
| [muse.yaml](muse.yaml) | `meta/muse-spark-1.3` | `muse/runs.db` | `muse/reports` |

Both select the browser worker, container root, automatic execution, a
one-hour timeout, 1,000 maximum model turns and 1 MiB per result.
`max_tokens: 0` disables the cumulative token limit. Neither configuration
preloads repositories or worker credentials. The model decides how to
retrieve the source. Record the commit each model inspected.

## Prepare

From the harness repository root, build and validate both configurations.

```sh
make build browser-image
./bin/incident validate --config benchmarks/weird-earth/glm.yaml
./bin/incident validate --config benchmarks/weird-earth/muse.yaml
docker network inspect incident-diagnostics
```

Provision the `incident-diagnostics` network with approved access to GitHub
and any required package sources. The host needs `OPENROUTER_API_KEY` and
access to the configured models. Obtain approval for the cost and set a
provider spending limit before either run.

## Run and review

```sh
task='Repository: https://github.com/kmesiab/weird-earth. A bug was reported where the model’s thoughts aren’t synced up with the display. Find the root cause and propose a patch.'
./bin/incident run --config benchmarks/weird-earth/glm.yaml --task "$task"
./bin/incident run --config benchmarks/weird-earth/muse.yaml --task "$task"
```

Save both run IDs. Select the matching configuration for each report and
replay. For example, replace `GLM_RUN_ID` with the first ID.

```sh
./bin/incident report --config benchmarks/weird-earth/glm.yaml --run-id GLM_RUN_ID
./bin/incident replay --config benchmarks/weird-earth/glm.yaml --run-id GLM_RUN_ID
```

Compare the reproduction, source revision, supporting evidence, patch
and test results. Record missing access and uncertainty. Keep generated
reports and databases out of commits.
