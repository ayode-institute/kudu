<!--
© 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
SPDX-License-Identifier: MIT

Licensed under the MIT License. See LICENSE in the repository root.
https://ayode.institute
-->

# This repository

Kudu provides durable, auditable, long-held leases over named resources. A lease
can name several resources and is granted as one atomic transaction. The live
lease document and one append-only history file per UTC day are JSON Lines tables
in a mounted Sassaby filesystem.

## Layout

| Path | What lives there |
|---|---|
| `client.go` | the lease client and its operations |
| `state.go`, `history.go` | the live state and the append-only history |
| `identity.go`, `fences.go`, `resources.go` | caller identity, fencing, resource names |
| `backend.go`, `sassaby.go` | the store boundary |
| `errors.go` | the published error values |
| `cmd/kudu` | the command-line surface |
| `tests/` | header, install, and behavioural checks |

## Commands

| Command | What it proves |
|---|---|
| `make check` | headers, `go vet ./...`, installer syntax, installer contract |
| `make test` | the full suite under the race detector |
| `make test-fuse` | real-mount behaviour, on Linux with accessible `/dev/fuse` |
| `make build` | the binary builds |

## Environment

Go 1.26.0. Filesystem behaviour is proven against a real temporary mount, not an
in-memory backend. Never test against a user's mounted filesystem or backing
store; never remount or reinstall without a task that calls for it.

## Invariants that must hold

- The lease document and the history row are public contracts. Changing a
  field's meaning requires a new format identifier and a `README.md` update.
- Atomicity, content-version preconditions, and rejection of invalid input are
  the contract.
- Kudu is a local lease store. Do not add remote tracker, identity, or
  hosted-service integration; the guard test enforces this.
- Concurrency claims require a real-mount test. An in-memory backend cannot prove
  that the mounted store's compare-and-swap behaves as documented.
- Apply the public MIT header as `tests/check_headers.sh` defines it, and keep
  `LICENSE` and `THIRD-PARTY-NOTICES.txt` embedded in the binary.

## Out of scope

Remote coordination, hosted identity, and any change that makes the lease
document's meaning depend on a deployment.
