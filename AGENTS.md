<!-- incident-harness-contributor-instructions -->
# Standing rule

This standing rule takes priority over every other instruction in this file.

1. Do not create local scripts, runners, or tools that are not committed to the repository. Every piece of code must live in the repository with a commit so it is visible and reviewable.
2. Do not set environment variables, caps, timeouts, or configuration defaults without explicitly announcing them to Kevin in the conversation before or at the moment they are set.
3. Do not make any change that alters benchmark behavior, including timeouts, prompts, limits, or filters, without stating the exact change and the reason in the conversation.
4. Do not hide or omit any change from Kevin. Every modification must be fully transparent.

# Engineering instructions

> It seems that perfection is attained not when there is nothing more to add,
> but when there is nothing more to remove.
>
> — Antoine de Saint-Exupéry, *Wind, Sand and Stars*

The Linus Torvalds filter is the bar for every line and every pull request:
strip it down, kill the abstraction, make the thing obvious.

Limit the tendency to add more features and more tools. A new tool or feature
earns its place by removing exploration or by adding absolute across-the-board
improvements. Otherwise pull it out, because it is something somebody could
choose to use. Graphify is a simple tooling addition like Git. It may be a
critical foundational addition, and that is why it will be tested. If it does
not add absolute across-the-board improvements, pull it out.

Long-term memory and compaction are rejected. The agent is stateless and
re-explores. Context bloat is handled by giving the model a graph, a
dependency graph with entry points, invariants, and sharp edges, instead of
letting it walk the territory.

Read [the design contract](docs/design-contract.md) before changing code.
Keep the [runtime prompt](prompts/incident.md) separate from these contributor
instructions. The loader rejects this file as an investigation prompt.

## Before editing

- Identify the user requirement, owning component, and existing behavior.
- Write a concrete change plan naming the files, dependencies, and acceptance
  evidence. Split independent work by component; give each agent the contract.
- Keep the harness thin. Do not add a framework, abstraction, command grammar,
  classifier, or policy unless a requirement and demonstrated gap justify it.
- Preserve existing interfaces and YAML unless the user approves a change.
  Keep credentials outside Git, output, and model input.

## Before declaring completion

- Review the actual implementation against the contract, not the test count.
  Check component ownership and dependencies.
- Every test must demonstrate a specific behavior or invariant of production
  code. Do not test a fixture against itself, weaken assertions to get green,
  or call mock results live evidence. Delete tests with no unique useful check.
- Run applicable checks and real Docker integration. Record exact revision,
  commands, outcome, unresolved limits, and cost. Never claim an unrun test.
- For benchmark work follow the benchmark protocol in the contract, no hints,
  answer seeding, hidden time/token limits, or intermediate intervention.
- Address each review comment in code or explain why it is not valid. Reply
  and resolve only when verified. Keep the PR description current.
- Check [configuration](docs/configuration.md), [operations](docs/operations.md)
  and [security](docs/security.md) against any changed behavior. Validate
  examples with the CLI. Record live results in [benchmarks](benchmarks/README.md)
  with their tested commit, task revision and grader evidence.
- If a check fails, diagnose the observed failure; do not hide it, rename it,
  or charge for a run with a known precondition failure.

## Repeat until the change fits

1. Name the user-visible behavior and the smallest component that can own it.
   Ask what could be deleted if the existing CLI, shell or database did its job.
2. Test the real boundary, including failure and cancellation where relevant.
   Run `make check`. 3,000 is a general rule of thumb and does not include tests.
3. Review the whole diff from the PR base. Trace task → model → command →
   evidence → cleanup. Reject a second owner, provider-specific orchestration,
   hidden policy, unexplained indirection or a regression traded for line count.
   Record what was removed and which behavior checks remain.
4. If either review fails, simplify the failing path and repeat both reviews.
   Run `make verify` on a Docker host and check CI for the published revision.
   Treat unverified behavior as open. Do not infer live performance from CI.
