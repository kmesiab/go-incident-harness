# Go Incident Harness

**Smart models, thin harness.**

Give a model an incident, a Linux terminal and a set of limits. It chooses
commands, examines their output and writes a root cause analysis. The Go CLI
runs on the host, calls the model through OpenRouter by default, and records
the investigation in SQLite. Only the workstation runs in Docker.

## Why a thin harness?

Our premise is that a capable model already knows how to investigate a
problem at a Linux terminal. Give it a clear assignment, the right tools
and access to the evidence. **Let the model decide what to try next.**

Suppose a report says the longest request took 9 ms, but one request took
100 ms. A DevOps engineer with the script can test how it sorts the values.
A reverse engineer with only the compiled program can inspect how it
compares them. If the comparison is correct, either engineer might ask
whether the 100 ms request ever made it into the input.

That change of direction is why we keep the investigation strategy out of
the harness. The model can follow the evidence without waiting for a
developer to anticipate each possible explanation.

### Four personas, one terminal interface

We [added the reverse engineer](https://github.com/kmesiab/go-incident-harness/pull/9)
without changing a line of Go, then the bug-bounty hunter, then the
mobile app auditor, each the same way.
All four personas use `incident run`. The
operator describes the job and equips the workstation in YAML.

| Setting | [Incident response](harness.example.yaml) | [Reverse engineering](personas/reverse-engineer.yaml) | [Bug-bounty hunting](personas/bug-bounty.yaml) | [Mobile auditing](personas/mobile-audit.yaml) |
| --- | --- | --- | --- | --- |
| `agent.role` | Senior DevOps Engineer | Reverse Engineer | Bug Bounty Hunter | Mobile App Auditor |
| `agent.instructions` | [Reproduce the problem and test a fix](prompts/incident.md) | [Inspect the binary and cross-check the findings](prompts/reverse-engineer.md) | [Prove the flaw, pin the versions, disclose privately](prompts/bug-bounty.md) | [Decompile the app and trace data egress](prompts/mobile-audit.md) |
| `environment.image` | `incident-worker:local` | `incident-worker:ghidra` | `incident-worker:bughunter` | `incident-worker:mobile` |
| `environment.tools` | No extra probes | Check for `analyzeHeadless`, `ghidra-analyze`, `java` and `file` | Check for `gcc`, `clang`, `make`, `valgrind`, `osv-scanner` and `file` | Check for `jadx`, `apktool`, `ktool`, `plistutil`, `java`, `file` and `analyzeHeadless` |

The image supplies the software. The harness checks for the listed
executables and gives the model one tool, `command`, with a single
`shell` argument. The model invokes Ghidra through the same interface it
uses for `sort`. The Ghidra skill is ordinary text in the instructions.
You can change `agent.model` independently of the persona.

### Who decides what?

**The operator sets the boundaries.** You choose the repositories,
credentials and network available to the worker. You set time and iteration
limits, choose whether to cap token usage and decide whether to review
each command before it runs.

**The harness runs and records the work.** It provisions the worker,
applies the approval rules and run limits, and returns command output and
exit status. It flags truncated output and carries the command history,
results and job updates into subsequent model requests. It records
redacted events in SQLite and cleans up the worker when the run ends.

**The model owns the investigation.** It chooses what to test, interprets
the results and decides when it has enough evidence to answer. Its report
should explain what it found, how it checked its conclusion and what
remains uncertain.

When adding a capability, ask what an engineer would need at the terminal.
Put domain knowledge in the instructions and software in the worker.
Reserve changes to the [harness](docs/design-contract.md) for work shared
across roles, such as tracking a long-running command or recovering a
report after an interrupted run.

## First investigation

A script reports that the longest request took 9 ms, even though one request
took 100 ms. You'll give the model the command, review what it runs and
check its explanation against the output.

### 1. Build the CLI and worker

Use Bash on a dedicated Linux host or VM with Git, Make, Go 1.26.12 or
later, the Docker CLI and a running Docker daemon. Use the same terminal
throughout.

```bash
git clone https://github.com/kmesiab/go-incident-harness.git
cd go-incident-harness
docker info
make build worker-image
```

If `docker info` can't reach the daemon, fix that before running `make`.
The build creates `./bin/incident` and the Docker image `incident-worker:local`.

### 2. Set up command review

The [example configuration](harness.example.yaml) runs commands automatically
as root inside the container. For this exercise, make a copy that asks you
to approve each command and runs it as the unprivileged `incident` user.

```bash
sed -e 's/^sentinel: auto.*/sentinel: prompt/' \
    -e 's/^  user: root.*/  user: incident/' harness.example.yaml > harness.yaml
./bin/incident validate
```

You should see `configuration valid`. The CLI reads `harness.yaml` by
default and resolves the prompt, database and report paths relative to it.
Validation reads the configuration and prompt without contacting OpenRouter.

The worker has no network access, repositories or credentials. The CLI on
the host needs internet access to call OpenRouter.

### 3. Run the investigation

**OpenRouter charges for model calls.** Set a spending limit before you
run the example. It uses `openai/gpt-4.1-mini` through OpenRouter.
If you haven't already set `OPENROUTER_API_KEY`, enter it at the hidden
prompt in Bash.

```bash
read -rsp 'OpenRouter API key: ' OPENROUTER_API_KEY
echo
export OPENROUTER_API_KEY
```

Give the model the failing command and the result you expected.

```bash
./bin/incident run --task 'This command should print the longest request time in milliseconds:
printf "%s\n" 9 100 20 | sort | tail -n 1
It prints 9. Reproduce the problem, explain why and test a fix.'
```

Save the value after `run_id=`. At each `[y/N]` prompt, read the proposed
command. Type `y` to run it or press Enter to decline. When the run ends,
look for `status=complete`. If it stops early, keep the ID so you can
[inspect the partial results](docs/operations.md#run-and-recovery).

### 4. Check the report

Paste the ID when prompted. Leave out the `run_id=` prefix.

```bash
read -rp 'Run ID: ' RUN_ID
./bin/incident report --run-id "$RUN_ID"
```

Check the explanation yourself. By default, `sort` compares text, so
`9` comes after `100`. Numeric sorting puts `100` last.

```bash
printf "%s\n" 9 100 20 | sort -n | tail -n 1
```

To see which commands the model ran and what they returned, read the
saved events. Replay prints one JSON object per line. It never runs the
commands again.

```bash
./bin/incident replay --run-id "$RUN_ID"
```

Both commands read `./data/runs.db` without calling the model. The CLI
also saves the final report in `./reports/<run-id>.md`. Each new run
starts a separate conversation. The model cannot query the run database.

### Investigate your own incident

Replace the task above with your own question, or [supply a JSON event](docs/operations.md#validate-and-run)
with `--event` instead of `--task`. The worker cannot see files in your
host checkout. If the investigation needs source code or service access,
review [worker permissions](docs/security.md#worker-permissions) and
[configure the repositories and credentials](docs/configuration.md) first.

## Operator guides

| Task | Guide |
| --- | --- |
| Set the model, limits, worker image, repositories and credentials | [Configuration reference](docs/configuration.md) |
| Launch the reverse-engineer persona with Ghidra | [Reverse-engineer persona](docs/operations.md#reverse-engineer-persona) |
| Supply an event, inspect a job or recover a report | [Operations](docs/operations.md) |
| Review what the host, worker and provider can see | [Security](docs/security.md) |

## Development

Read [AGENTS.md](AGENTS.md) and the [design contract](docs/design-contract.md)
before making changes. The model receives [the runtime prompt](prompts/incident.md).

```sh
make test         # Local tests, including HTTP and SQLite
make check        # 3,000 production Go line limit, imports, formatting, vet, race, build and YAML
make verify       # All local checks plus real Docker integration
```

The line limit counts production Go files, excluding tests. Comments and blank lines still count. 3,000 is a general rule of thumb and does not include tests.
[CI](.github/workflows/ci.yml) runs the Go and Docker jobs separately.
See [development checks](docs/operations.md#development) for image targets
and network requirements.
