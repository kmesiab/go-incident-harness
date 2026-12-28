# Harness benchmarks

## Terminal-Bench 2.1

### Nemotron 3.5 Lightning on 85f01b3

The [CLI](https://github.com/kmesiab/go-incident-harness/commit/85f01b390b925e65f004adf0485523f704b33946032d921cc59edfb6fae97021) ran four selected tasks with
`nvidia/nemotron-3.5-lightning:free` through OpenRouter. Only the log task
passed on the first attempt. The Git task timed out. A single HTTP 502
ended each of the other two runs.

| Task and log | Attempt | Checks passed | CLI time | Commands | Outcome |
| --- | --- | ---: | ---: | ---: | --- |
| [build-pmars](https://github.com/kmesiab/go-incident-harness/actions/runs/52195659553/job/161405395511) | First | No tests ran | 85.87 s | 27 | HTTP 502 |
| [custom-memory-heap-crash](https://github.com/kmesiab/go-incident-harness/actions/runs/52195659553/job/161405395377) | First | 5/6 | 56.43 s | 7 | HTTP 502 |
| [fix-git](https://github.com/kmesiab/go-incident-harness/actions/runs/52195659553/job/161405395237) | First | 0/2 | 900.68 s | 64 | Timed out |
| [log-summary-date-ranges](https://github.com/kmesiab/go-incident-harness/actions/runs/52195659553/job/161405395382) | First | 2/2 | 64.07 s | 6 | Passed |
| [build-pmars](https://github.com/kmesiab/go-incident-harness/actions/runs/52196089380/job/161406773048) | Second | No tests ran | 901.02 s | 198 | Timed out |
| [custom-memory-heap-crash](https://github.com/kmesiab/go-incident-harness/actions/runs/52196089380/job/161406773424) | Second | 1/6 | 1809.68 s | 92 | Timed out |

The second attempts used fresh containers. A test proxy could repeat
the same request up to twice on HTTP 502, 503 or 504.
Neither run received one of those errors, so the proxy never retried a
request. Both runs hit the time limit. The heap changes left only one
check passing, down from five on the untouched image.

OpenRouter reported $0 for 396 responses and 10,502,216 tokens. The CLI
recorded 10,449,782 tokens. The difference of 52,434 tokens came from the
last heap response, which arrived after the CLI timed out.

#### What got in the way

- **Provider errors.** The [model client](https://github.com/kmesiab/go-incident-harness/blob/85f01b390b925e65f004adf0485523f704b33946032d921cc59edfb6fae97021/internal/model/client.go#L83)
  returned an error on the first 502. The CLI ended both investigations
  without giving the model another chance to finish.

- **Git recovery.** The [harness](https://github.com/kmesiab/go-incident-harness/blob/85f01b390b925e65f004adf0485523f704b33946032d921cc59edfb6fae97021/internal/model/protocol.go#L53)
  said no repositories were checked out. The image already contained one.
  The model found it on command 3, expired the reflog on command 20 and
  merged a different commit on command 48. The first 64 model responses took 858 seconds.
  The 64 commands took 18 seconds from dispatch to recorded result.
- **Log analysis.** The worker took 14.67 seconds to start, including
  [installing Git](https://github.com/kmesiab/go-incident-harness/blob/85f01b390b925e65f004adf0485523f704b33946032d921cc59edfb6fae97021/internal/worker/image.go#L33). None of the six commands used Git.
- **pMARS.** The first run stopped during a package installation. On the
  second run the model wrote four Debian package sources without blank
  lines between them. APT could no longer find the compiler. The grader
  could not install its dependencies on either attempt. Both runs recorded
  reward 0 without running the tests.
- **Command history.** On the second pMARS run the [CLI](https://github.com/kmesiab/go-incident-harness/blob/85f01b390b925e65f004adf0485523f704b33946032d921cc59edfb6fae97021/internal/model/protocol.go#L62)
  sent 13.51 MB of tool messages. Of that, 13.37 MB repeated earlier
  results. The provider reported 5,966,400 cached prompt tokens out of
  6,244,193. The byte count measures request size. It cannot tell us how
  much time shorter requests would save.

#### How to reproduce the runs

The [untouched images](https://github.com/kmesiab/go-incident-harness/actions/runs/52195418794) all earned zero.
The [initial workflow](https://github.com/kmesiab/go-incident-harness/blob/db8bcd85e07d24d336088948907a98e2822ec2aa9c920a32f591502f17bd9371/.github/workflows/terminal-bench.yml)
and [retry workflow](https://github.com/kmesiab/go-incident-harness/blob/080b95a7b5b0f106d3c578edd2fd29130f079a51a722ff62677eeabf25092acc/.github/workflows/terminal-bench.yml)
record the [task revision](https://github.com/harbor-framework/terminal-bench-2-1/tree/12b7565679ce5006230b820666353673a133db93),
image digests, [prompt](https://github.com/kmesiab/go-incident-harness/blob/85f01b390b925e65f004adf0485523f704b33946032d921cc59edfb6fae97021/prompts/incident.md), launch settings and grading commands.
The heap task had 30 minutes. Each other task had 15 minutes.
The harness allowed 1,000 turns and 1 MiB per result with no token cutoff.
Each grader ran after the CLI exited, with one CPU and 2 GiB of memory.
Those resource limits applied only to grading. CLI time includes setup
and saving the worker filesystem for grading.

### Incident prompt comparison on 643cc6b

The runner built the CLI once per job from [643cc6b](https://github.com/kmesiab/go-incident-harness/commit/643cc6b47fccf4efd763c4abe3c09fd7cda902392dea3d3e5e5e5bab83df4a9b).
It tested the [original prompt](https://github.com/kmesiab/go-incident-harness/blob/8d1bcd0474024c9937ee71aef4b3740d6ceb7b9b7469d33c38e20f1274a3dbd0/prompts/incident.md)
and the [revised prompt](https://github.com/kmesiab/go-incident-harness/blob/643cc6b47fccf4efd763c4abe3c09fd7cda902392dea3d3e5e5e5bab83df4a9b/prompts/incident.md)
with that binary. Before forwarding each request to OpenRouter, the
runner checked that the system message began with the configured role
and the selected prompt. The verifier graded the worker filesystem after
the CLI exited. It did not assess the accuracy of the incident report.

| Task and log | Model | Prompt | Run | Checks | Reward | Seconds | Commands | Tokens | USD |
| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [custom-memory-heap-crash](https://github.com/kmesiab/go-incident-harness/actions/runs/52132109037/job/161201165802) | GLM 5.4 | revised | complete | 6/6 | 1 | 611.61 | 48 | 942,802 | 0.77584912 |
| [custom-memory-heap-crash](https://github.com/kmesiab/go-incident-harness/actions/runs/52132109037/job/161201165802) | GLM 5.4 | original | stopped | 5/6 | 0 | 417.69 | 33 | 420,769 | 0.43680164 |
| [build-pmars](https://github.com/kmesiab/go-incident-harness/actions/runs/52132109037/job/161201166156) | GLM 5.4 | original | complete | 4/4 | 1 | 138.43 | 54 | 573,332 | 0.19471816 |
| [build-pmars](https://github.com/kmesiab/go-incident-harness/actions/runs/52132109037/job/161201166156) | GLM 5.4 | revised | complete | 4/4 | 1 | 87.09 | 15 | 349,267 | 0.16826504 |
| [fix-git](https://github.com/kmesiab/go-incident-harness/actions/runs/52134487039/job/161208757252) | GLM 5.4 | original | complete | 1/2 | 0 | 184.45 | 37 | 342,521 | 0.19031520 |
| [fix-git](https://github.com/kmesiab/go-incident-harness/actions/runs/52134487039/job/161208757252) | GLM 5.4 | revised | stopped | 1/2 | 0 | 214.44 | 34 | 258,462 | 0.24454704 |
| [fix-git](https://github.com/kmesiab/go-incident-harness/actions/runs/52134487039/job/161208757435) | Ling 3.2 Flash | revised | complete | 2/2 | 1 | 394.26 | 63 | 1,130,227 | 0.12893490 |
| [fix-git](https://github.com/kmesiab/go-incident-harness/actions/runs/52134487039/job/161208757435) | Ling 3.2 Flash | original | stopped | 0/2 | 0 | 569.55 | 49 | 929,789 | 0.13329210 |
| [fix-git](https://github.com/kmesiab/go-incident-harness/actions/runs/52136724659/job/161215946134) | GLM 5.4 | revised | retry, stopped | 0/2 | 0 | 327.55 | 28 | 247,345 | 0.38797724 |
| [fix-git](https://github.com/kmesiab/go-incident-harness/actions/runs/52137530557/job/161218543732) | Ling 3.2 Flash | original | retry, complete | 2/2 | 1 | 245.89 | 63 | 807,239 | 0.08885166 |

Each pair of runs shared a spending limit. In three pairs, the
runner stopped the second run when it could no longer reserve the maximum
cost of another response. Those rows show the grader's score on unfinished
work. Each retry started from the untouched image.

The GLM retry also stopped at its spending limit. Ling passed both checks
with each prompt in its completed attempts. It ran 63 commands each time.
The revised prompt took 148.37 seconds longer and cost $0.04008324 more.
The completed comparisons showed no increase in reward. The sample is too
small to establish whether the prompt helps or hurts performance.

GLM 5.4 used multiple providers for pMARS. The revised run used 15 commands
instead of 54, but a single attempt per prompt with different providers
cannot establish a speedup. For `fix-git`, GLM used Inworld and Ling used
DeepInfra throughout.

The [task revision](https://github.com/harbor-framework/terminal-bench-2-1/tree/12b7565679ce5006230b820666353673a133db93)
and the [heap and pMARS images](https://github.com/kmesiab/go-incident-harness/actions/runs/52041810388)
match the earlier evaluation below. The [untouched fix-git image](https://github.com/kmesiab/go-incident-harness/actions/runs/52132326054)
failed both checks. Its digest was
`alexgshaw/fix-git@sha256:389b9c8247610c2c5be080b1ac00429007c2c69bf57f7f26c79f0f75ba2d5c74`.
The CLI had 30 minutes for the heap task and 15 minutes for each other task.

OpenRouter reported **$2.74955210** for 253 responses and
6,001,753 tokens across these attempts. Elapsed time excludes grading.

The archived workflows record the exact configuration, limits and commands for
[heap and pMARS](https://github.com/kmesiab/go-incident-harness/blob/e06e7262bded1775bc3cac76fb1c8e8a9506bbce99cd51a1efbaaf7eec7d67e1/.github/workflows/terminal-bench.yml),
[fix-git](https://github.com/kmesiab/go-incident-harness/blob/654cd4c7aea7a6f9e814c51a5db8639e85f6b12cb563b5dbe0c3fe725f374ee8/.github/workflows/terminal-bench.yml),
[GLM retry](https://github.com/kmesiab/go-incident-harness/blob/c799b5de202fcfd4b909bcafb3a440c497372a93750d4bb5c943fc4f0bab0e1b/.github/workflows/terminal-bench.yml), and
[Ling retry](https://github.com/kmesiab/go-incident-harness/blob/99167f381da5f5b0008a6f35c2e5e2824a5691b389ff0a84b04e1d2b43f8dff2/.github/workflows/terminal-bench.yml).

### Results on 865c816

GLM 5.4 (`z-ai/glm-5.4`) through OpenRouter passed **both selected tasks** on
[`865c816`](https://github.com/kmesiab/go-incident-harness/commit/865c816db734be410899776a7847d4142e13870fd0296f27d1ff93e78f907228).
This run tested [PR #2](https://github.com/kmesiab/go-incident-harness/pull/2).
The merged revision [`7fb9609`](https://github.com/kmesiab/go-incident-harness/commit/7fb9609dbfd0da373891fd1cdd16dfd99b33a4cee53a464a596dca02ff257132)
includes subsequent changes to configuration, storage and job observation.
It has no recorded Terminal-Bench score.

| Task and job log | Baseline tests | Final tests | Reward | CLI time | Commands | Tokens | Reported USD |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [custom-memory-heap-crash](https://github.com/kmesiab/go-incident-harness/actions/runs/52071895957/job/161008424670) | 5/6 | 6/6 | 1 | 238.68 s | 60 | 831,150 | 0.44543340 |
| [build-pmars](https://github.com/kmesiab/go-incident-harness/actions/runs/52071895957/job/161008424865) | 0/4 | 4/4 | 1 | 105.55 s | 16 | 271,682 | 0.11159995 |

The 55 provider responses reported **1,102,832 tokens** and **$0.55703335**
in total. CLI elapsed time excludes grading. Both CLI processes exited 0.
The pMARS build finished successfully. A separate polling command was still
running during cleanup, so its exit status remained unknown in event 52.
The grader verified all four pMARS requirements independently.

#### Reproduction record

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

### Worker startup and command timing on 9b379ef

The [CLI](https://github.com/kmesiab/go-incident-harness/commit/9b379ef93e17ae375f7a688de85f5b9e3b0d27d853fcabc2fc5c768cc88bc05a)
ran [log-summary-date-ranges](https://github.com/harbor-framework/terminal-bench-2-1/tree/12b7565679ce5006230b820666353673a133db93/tasks/log-summary-date-ranges)
with `nvidia/nemotron-3.5-lightning:free` through OpenRouter.
The [runner](https://github.com/kmesiab/go-incident-harness/blob/9469330c3f0bbe2a2864c75268cd24fbad1ef527cfb006ab7463e4b158c90c02/.github/workflows/terminal-bench.yml)
used the original incident prompt and omitted `environment.workspace`.
The worker started in `/app` without building a new image.

| Run | Checks | Reward | Seconds | Commands | Median overhead | Tokens | Cost |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [85f01b3](https://github.com/kmesiab/go-incident-harness/actions/runs/52195659553/job/161405395382) | 2/2 | 1 | 64.07 | 6 | 285 ms | 61,863 | $0 |
| [9b379ef](https://github.com/kmesiab/go-incident-harness/actions/runs/52203119979/job/161429296526) | 2/2 | 1 | 62.18 | 12 | 111 ms | 77,188 | $0 |

Overhead is the time between the command and result events minus the
command’s runtime in the worker. The model issued different commands in
each run. The second run used more tokens.

An [earlier attempt](https://github.com/kmesiab/go-incident-harness/actions/runs/52202770139/job/161428174711)
stopped before inference because Docker omitted the optional `Volumes`
field. The CLI now accepts images without that field.

## Other checks

- [Weird Earth](weird-earth/README.md) defines a separate model comparison
  with no official Terminal-Bench grader.
- [TestWorkstation](../tests/integration/cli_test.go) exercises a real Docker
  worker with scripted model responses. It measures integration behavior.
- Follow the [benchmark protocol](../docs/design-contract.md#5-benchmark-integrity)
  before scheduling another paid evaluation.
