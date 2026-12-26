<!-- incident-harness-contributor-instructions -->
# Engineering instructions

Read [the design contract](docs/design-contract.md) before changing code.
Use `prompts/incident.md` for incident investigations, not this file.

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
- If a check fails, diagnose the observed failure; do not hide it, rename it,
  or charge for a run with a known precondition failure.
