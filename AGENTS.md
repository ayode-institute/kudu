<!--
© 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
SPDX-License-Identifier: MIT

Licensed under the MIT License. See LICENSE in the repository root.
https://ayode.institute
-->

# Kudu contributor and agent conventions

Use the public MIT conventions in this repository: the ĀYŌDÈ copyright notice
and `SPDX-License-Identifier: MIT`. The required notice, comment syntax and
placement are stated in `tests/check_headers.sh`, which `make check` runs.

- Preserve the standard header at the start of Go and documentation sources; in
  shell scripts place it immediately after the shebang. Use the matching comment
  syntax for other covered source types.
- Keep the full MIT text in root `LICENSE`. Do not insert headers into JSON,
  binaries, or configuration formats without comment support.
- Preserve third-party attribution. Update `THIRD-PARTY-NOTICES.txt` when a
  dependency is added; it and `LICENSE` are embedded in the binary and shown by
  `kudu --license`. Include both text files with release packages.
- Keep `README.md` behavior and examples aligned with the implementation.
  Preserve atomic mutations, content-version preconditions, and rejection of
  invalid input.
- Run `make check` and `make test` after changes. For filesystem behavior, run
  `make test-fuse` on Linux with accessible `/dev/fuse`; report skipped checks.
- Never test against a user's mounted filesystem or backing store. Use
  temporary mounts and directories. Do not remount or reinstall without a task
  that calls for it.
- The lease document and history row are public contracts. Changing a field's
  meaning requires a new format identifier and a README update.
- Kudu is a local lease store. Do not add remote tracker, identity or
  hosted-service integration; the guard test enforces this.
- Concurrency claims require a real-mount test. An in-memory backend cannot
  prove that the mounted store's compare-and-swap behaves as documented.

## Code retrieval

`.puku.json` selects the curated documentation and source paths for puku. When
puku is available, build or refresh the index (`puku index build` or
`puku index refresh`) and use its code-graph and search commands (`puku query
callers|affected|symbol|references|explain`, `lexical|exact|semantic|hybrid`)
to inspect callers and documentation. Verify cited files before relying on an
answer; puku is a static index, not proof of behaviour.

## Workflow

Every change travels the same five steps: plan, plan review, implement, review,
merge. The normative description is [.agents/workflow.md](.agents/workflow.md);
the state machine is [.agents/machine.json](.agents/machine.json); this
repository's layout, commands and prerequisites are
[.agents/repository.md](.agents/repository.md).

Optional board automation is project-owned under
[.agents/board/](.agents/board/); it is disabled unless `transition-map.json`
sets `enabled: true`.

- A plan names its files, its proof and its non-goals. A plan that cannot name
  its proof is refused.
- `make check` green is the floor, not the proof: a behaviour change needs a test
  that fails without it.
- A review verdict is `approve`, `request_changes` or `blocked`, bound to a
  commit. A green check proves no behaviour.
- Only a reviewed, approved commit is merged to `main`. Never force-push `main`.
- Identity is the operator's own: `git` and `gh` resolve it. Never commit a
  token, a username or a credential.
