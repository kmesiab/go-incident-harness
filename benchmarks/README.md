# Harness benchmarks

## Terminal-Bench 2.1

GLM 5.4 (`z-ai/glm-5.4`) through OpenRouter passed **both selected tasks** on
[`865c816`](https://github.com/kmesiab/go-incident-harness/commit/865c816db734be410899776a7847d4142e13870fd0296f27d1ff93e78f907228).
This is the latest recorded live evaluation for [PR #2](https://github.com/kmesiab/go-incident-harness/pull/2).
The merged revision [`7fb9609`](https://github.com/kmesiab/go-incident-harness/commit/7fb9609dbfd0da373891fd1cdd16dfd99b33a4cee53a464a596dca02ff257132)
includes subsequent changes to configuration, storage and job observation.
It has no recorded Terminal-Bench score.

### Results on 865c816

| Task and job log | Baseline tests | Final tests | Reward | CLI time | Commands | Tokens | Reported USD |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [custom-memory-heap-crash](https://github.com/kmesiab/go-incident-harness/actions/runs/52071895957/job/161008424670) | 5/6 | 6/6 | 1 | 238.68 s | 60 | 831,150 | 0.44543340 |
| [build-pmars](https://github.com/kmesiab/go-incident-harness/actions/runs/52071895957/job/161008424865) | 0/4 | 4/4 | 1 | 105.55 s | 16 | 271,682 | 0.11159995 |

The 55 provider responses reported **1,102,832 tokens** and **$0.55703335**
in total. CLI elapsed time excludes grading. Both CLI processes exited 0.
The pMARS build finished successfully. A separate polling command was still
running during cleanup, so its exit status remained unknown in event 52.
The grader verified all four pMARS requirements independently.

### Reproduction record

- [Task source at 12b7565](https://github.com/harbor-framework/terminal-bench-2-1/tree/12b7565679ce5006230b820666353673a133db93)
  supplied the official instructions, published images and verifiers.
- The [baseline run](https://github.com/kmesiab/go-incident-harness/actions/runs/52041810388)
  graded each untouched image separately. Both baseline rewards were zero.
- The [evaluation run](https://github.com/kmesiab/go-incident-harness/actions/runs/52071895957)
  launched each task once with the [operator prompt at 865c816](https://github.com/kmesiab/go-incident-harness/blob/865c816db734be410899776a7847d4142e13870fd0296f27d1ff93e78f907228/prompts/incident.md).
  No repositories or worker credentials were preconfigured. The harness
  installed its mandatory Git baseline for pMARS.
- The [archived workflow](https://github.com/kmesiab/go-incident-harness/blob/2d5838283b8cc48157ef38e3b4986a057217377dcfae9a12ed8f49db43246305/.github/workflows/terminal-bench.yml)
  records the launch YAML, spending controls and grading steps. A loopback
  service tracked usage and capped spend. A Docker wrapper captured the
  worker filesystem at cleanup. Grading began after the CLI exited. The
  workflow was removed after evaluation.

| Published image | SHA-256 digest | Timeout | Spend cap |
| --- | --- | ---: | ---: |
| `alexgshaw/custom-memory-heap-crash` | `1895d7d6240d5fb2ec774d6bfdd1057d170f8d199c15c582e4585d3c63802557` | 30 min | $2.30 |
| `alexgshaw/build-pmars` | `57a82706f7491e0b2d1ff7e927e97ae5339892dd09c47ac43290b4ba1f5abc6f` | 15 min | $1.70 |

Both runs used automatic approval, a root worker, Bash, 1,000 maximum model
turns, a 1 MiB result limit and no cumulative token cutoff.

### Earlier run

On December 25, 2026, [`f265c64`](https://github.com/kmesiab/go-incident-harness/commit/f265c64c90ac2ff01e694c5e0b2181b8b2a1cef800de68b559be13044c9e64df)
also passed these tasks with GLM 5.4. The [earlier record](https://github.com/kmesiab/go-incident-harness/blob/7fb9609dbfd0da373891fd1cdd16dfd99b33a4cee53a464a596dca02ff257132/README.md#terminal-bench-results)
lists 8m 20s for the heap task and 3m 01s for pMARS. Single attempts on two
tasks cannot establish comparative speed, full-suite performance or accuracy
on a production incident.

## Other checks

- [Weird Earth](weird-earth/README.md) defines a separate model comparison
  with no official Terminal-Bench grader.
- [TestWorkstation](../tests/integration/cli_test.go) exercises a real Docker
  worker with scripted model responses. It measures integration behavior.
- Follow the [benchmark protocol](../docs/design-contract.md#5-benchmark-integrity)
  before scheduling another paid evaluation.
