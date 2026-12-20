<!--
© 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
SPDX-License-Identifier: MIT

Licensed under the MIT License. See LICENSE in the repository root.
https://ayode.institute
-->

# Kudu

Kudu provides durable, auditable, long-held leases over named resources. A
lease can name several resources and is granted to one caller as a single
atomic transaction. The live lease document and one append-only history file per
UTC day are stored as JSON Lines tables in a mounted
[Sassaby](https://github.com/ayode-institute/sassaby) filesystem.

Kudu records, for every transition, the caller's opaque identity, the operating
system process that made the claim, the resources involved, the exact state
version the transition started from and produced, and the UTC time of the
commit. A later reader can therefore answer who held a resource, when the hold
began, how long it lasted, and why it ended.

![A greater kudu in Kruger National Park, South Africa](https://upload.wikimedia.org/wikipedia/commons/thumb/8/80/Greater_kudu_%28Tragelaphus_strepsiceros%29_male_Kruger.jpg/960px-Greater_kudu_%28Tragelaphus_strepsiceros%29_male_Kruger.jpg)

*A greater kudu (Tragelaphus strepsiceros) in Kruger National Park, South Africa. Photograph: Charles J. Sharp, CC BY-SA 4.0, via [Wikimedia Commons](https://commons.wikimedia.org/wiki/File:Greater_kudu_%28Tragelaphus_strepsiceros%29_male_Kruger.jpg).*

**Status: initial implementation.** The library, command line tool and tests
implement the contract below. Read [Limits](#limits) before relying on it for
valuable work.

## Contents

- [Concepts](#concepts)
- [Requirements](#requirements)
- [Build and install](#build-and-install)
- [Quick start](#quick-start)
- [The lease document](#the-lease-document)
- [History](#history)
- [Transitions](#transitions)
- [Commands](#commands)
- [Atomicity and contention](#atomicity-and-contention)
- [Recorded identity](#recorded-identity)
- [Exit codes](#exit-codes)
- [Limits](#limits)
- [Tests](#tests)
- [Versioning and support](#versioning-and-support)
- [License](#license)

## Concepts

A **resource** is an opaque, case-sensitive name chosen by the caller. Kudu
assigns no structure to it; `alpha`, `bravo` and `widget/1` are equally valid.

A **lease** is one claim over one or more resources. A lease names a
**producer** (the caller's identity), an optional **subject**, **run** and
**instance**, an optional label map and free-form purpose, and the observed
process identity. The lease is granted all at once or not at all.

A **holder token** is generated at acquisition and returned once. Only its
SHA-256 hash is stored. Renewal and release require the token; verification does
not. The token is the capability that proves the caller still owns the lease.

A **fence** is a per-resource counter incremented on every grant of that
resource. A later holder sees a higher fence than an earlier one, so a process
that resumes after its lease expired can be distinguished from the current
holder.

A lease has a **time to live**. The holder renews it before it expires. An
expired lease is treated as free by the next acquisition, which removes it in
the same commit. This version has no scheduled reaper and no wait queue.

A **lock** is the other mode of the same claim. It is bounded by its holder, not
by time: it stays held until released or broken. Time only makes it **suspect**.
A suspect lock still blocks every acquirer. Only proof of the holder's death may
break it:

| Evidence | Meaning |
|---|---|
| `process-gone` | same host and boot, the holder's PID is absent |
| `boot-changed` | same host, a different boot ID |
| `holder-stopped` | the holder's own liveness record says stopped |
| `operator` | a named human decision |

Time passing is **not** evidence, and neither is unreachability: a partition
must not let a live writer lose its lock. `process-gone` and `boot-changed` are
verified by Kudu when the holder is on the same host; evidence from another
host is recorded as an attestation with `verified: false`, not rejected. A
suspect lock may be reclaimed with any proof kind. A **held** lock may be
reclaimed only when the proof is verified — a changed boot, or a PID that is
gone or reused — so a crashed holder is recovered at once without waiting out
the window; a held lock whose proof cannot be verified waits for its window or
an operator break. A lock is exclusive, so every resource it names must have
capacity 1. It records `suspectAfterSeconds`, `lastSeenAt` and `suspectAt`
instead of `expiresAt`.

## Requirements

- Linux.
- Go 1.26 or newer to build from source.
- A mounted Sassaby store supporting whole-file version preconditions and the
  append helper: `=VERSION` on a whole-file replacement and `[_count]` for one
  appended record. Kudu operates through the mounted filesystem and does not
  import Sassaby internals.

Kudu does not mount the store. Mount one first with Sassaby, for example:

```sh
mkdir -p "$HOME/store-mount" "$HOME/store-backing"
sassaby mount "$HOME/store-mount" --source "$HOME/store-backing"
```

Mount permissions and host FUSE configuration still apply.

## Build and install

```sh
./install.sh --check        # report prerequisites; no changes
./install.sh --dry-run      # describe installation; no changes
./install.sh                # test, build and install
```

The installer requires no elevated privileges. The executable goes to
`~/.local/bin/kudu`; override with `KUDU_BIN_DIR`. License and dependency
notices go to `~/.local/share/kudu/licenses`; override with `KUDU_SHARE_DIR`.

Build manually:

```sh
go build -trimpath -o bin/kudu ./cmd/kudu
```

## Quick start

```sh
mkdir -p "$HOME/.kudu" && chmod 700 "$HOME/.kudu"

kudu init --root "$HOME/store-mount"

kudu acquire --root "$HOME/store-mount" \
  --resource alpha --resource bravo \
  --ttl 15m \
  --producer "worker-1" \
  --subject "job-42" \
  --label phase=prepare \
  --purpose "coordinate the two resources" \
  --token-file "$HOME/.kudu/job-42.token"

kudu verify --root "$HOME/store-mount" --lease lse_… --resource alpha
kudu status --root "$HOME/store-mount"
kudu renew --root "$HOME/store-mount" --lease lse_… \
  --token-file "$HOME/.kudu/job-42.token" --ttl 15m
kudu release --root "$HOME/store-mount" --lease lse_… \
  --token-file "$HOME/.kudu/job-42.token"
```

`acquire` prints the lease identifier, the resources, the per-resource fences,
the expiry, and the holder token. Use `--token-file` to write the token to a
new `0600` file instead of printing it. The file is never overwritten.

`shrink` drops resources that are no longer needed while keeping the rest of
the lease; dropping the last resource ends the lease. `expand` adds resources
back under the same lease id, leaving the existing grants, fences and expiry
untouched:

```sh
kudu shrink --root "$HOME/store-mount" --lease lse_… \
  --token-file "$HOME/.kudu/job-42.token" --resource bravo

kudu expand --root "$HOME/store-mount" --lease lse_… \
  --token-file "$HOME/.kudu/job-42.token" --resource bravo
```

`history` and `explain` are the audit surface:

```sh
kudu history  --root "$HOME/store-mount" --day 2026-12-11
kudu history  --root "$HOME/store-mount" --since 2026-12-01 --until 2026-12-11 \
  --resource alpha
kudu explain  --root "$HOME/store-mount" lse_…
kudu doctor   --root "$HOME/store-mount"
```

Every command accepts `--json` for a stable machine-readable result and
`--root` (or the `KUDU_ROOT` environment variable).

`acquire --json` returns an object with `lease` (the full lease record),
`token` (omitted when `--token-file` was used), `stateVersion`, and
`historyError` when the daily history append failed. `verify --json` returns
`verified`, `reason` and the lease view.

## The lease document

The live authority is `_leases/@state`, one JSON object. It is replaced as a
whole on every transition.

```json
{
  "format": "kudu-lock/v1",
  "seq": 2,
  "writeId": "w_…",
  "writtenAt": "2026-12-11T12:00:00Z",
  "writer": {"service":"kudu","version":"0.1.0","host":"alpha-host","pid":4242,"uid":1000,"gid":1000},
  "policy": {"defaultCapacity":1,"minTTLSeconds":60,"maxTTLSeconds":3600},
  "fences": {"alpha":1,"bravo":1},
  "leases": [
    {
      "leaseId": "lse_…",
      "tokenHash": "sha256:…",
      "resources": [
        {"resource":"alpha","grantedAt":"2026-12-11T12:00:00Z","fence":1},
        {"resource":"bravo","grantedAt":"2026-12-11T12:00:00Z","fence":1}
      ],
      "status": "held",
      "holder": {
        "producer": "worker-1",
        "subject": "job-42",
        "run": "…",
        "instance": "…",
        "labels": {"phase":"prepare"},
        "process": {"host":"alpha-host","pid":4242,"ppid":4000,"uid":1000,"gid":1000,
                    "bootId":"…","startTicks":123456,"executable":"/usr/local/bin/kudu"}
      },
      "purpose": "coordinate the two resources",
      "requestedAt": "2026-12-11T12:00:00Z",
      "acquiredAt": "2026-12-11T12:00:00Z",
      "renewedAt": "2026-12-11T12:00:00Z",
      "expiresAt": "2026-12-11T12:15:00Z",
      "ttlSeconds": 900,
      "renewalCount": 0
    }
  ],
  "recent": [ … the last 256 transitions … ],
  "history": {}
}
```

- `policy.defaultCapacity` is the number of concurrent leases allowed per
  resource unless `policy.capacity` names a different value. This version
  initializes capacity to one and does not expose a policy command.
- `fences` persists the last grant counter for each resource ever granted.
- `recent` is a bounded copy of the most recent transitions, used by `status`
  and to reconcile a failed history append. The daily files remain the durable
  history.
- `writer` identifies the process that committed the document, not necessarily
  the holder.

A lock row has no `expiresAt` or `ttlSeconds`. It carries:

```json
"mode": "lock",
"status": "suspect",
"suspectAfterSeconds": 900,
"lastSeenAt": "2026-12-11T12:00:00Z",
"suspectAt": "2026-12-11T12:15:00Z"
```

`status` is `held` while the heartbeat is current and `suspect` once the window
has passed. A read computes the current state from `suspectAt`; the persisted
row is marked on the next mutation.

The document is read and validated on every operation. A document whose format
is unknown, whose leases exceed capacity, whose fences move backwards, or whose
recent window disagrees with its sequence is refused as corrupt rather than
silently repaired.

## The lease id is a capability

`leaseId` is minted inside the acquiring transaction — `lse_<document seq>_<128
random bits>` — and written with the lease in the same compare-and-swap. The
store owns it: there is no request field that lets a caller choose one.

It is the *use* capability, not the *ownership* capability. The token proves
ownership and is required to renew, shrink or release; the id alone lets a
process verify or read a lease, which is what a protected service needs.

- `Acquire` returns it once, beside the token.
- `Get(id)` returns the whole node — resources with fences, holder, labels,
  purpose and timings — for a caller that already knows the id.
- `Verify(id, resources)` answers whether that lease currently holds them.
- `Status` does **not** enumerate ids: a listing returns holder summaries, the
  caller's own leases (`StatusRequest.Holder`) carry their ids, and
  `StatusRequest.IncludeIDs` returns all of them for an operator or the CLI.
- No returned view carries `tokenHash`.

## History

Each transition is appended to `_leases/@history-YYYYMMDD`, where the day is
the UTC date of the transition's commit time. The file is created on its first
record and is append-only thereafter. A day with no transitions has no file.

Records are appended through Sassaby's `[_count]` helper, which resolves the
next record index under the store's mutation lock, so concurrent writers cannot
overwrite one another. A transition that commits just before midnight is
written to the day it committed in, even if the append itself reaches the store
after midnight.

This version performs no retention or deletion. The `history` block in the
document records `retentionDays`, `oldestRetainedDay` and the last retention
actor for a future retention command, but nothing is removed automatically.
`doctor` checks that the daily files contain the transitions still present in
the recent window, and `doctor --fix` re-appends a recent row that is missing
from its day file.

## Transitions

Every history row has this shape:

```json
{
  "format": "kudu-history/v1",
  "seq": 2,
  "ts": "2026-12-11T12:00:00Z",
  "op": "acquire",
  "leaseId": "lse_…",
  "resources": ["alpha","bravo"],
  "remaining": [],
  "holder": { … },
  "purpose": "…",
  "labels": {"phase":"prepare"},
  "timing": {
    "requestedAt": "2026-12-11T12:00:00Z",
    "acquiredAt": "2026-12-11T12:00:00Z",
    "expiresAt": "2026-12-11T12:15:00Z",
    "ttlSeconds": 900,
    "waitedMillis": 0
  },
  "state": {
    "seq": 2,
    "writeId": "w_…",
    "fromVersion": "…",
    "toVersion": "…"
  },
  "fence": {"alpha":1,"bravo":1}
}
```

`op` is one of:

| Operation | Meaning |
|---|---|
| `genesis` | the document was initialized |
| `acquire` | a lease was granted |
| `renew` | a lease's expiry was extended |
| `release` | a lease ended, including by shrinking its last resource |
| `shrink` | named resources were dropped from a lease |
| `expand` | named resources were added to a held lease |
| `expire` | an expired lease was removed by an acquisition |
| `suspect` | a lock's heartbeat window passed; it still blocks |
| `break` | a lock was broken with evidence and removed |

A `break` row carries `evidence` and names the breaker in `by`; a `suspect` row
names the observer in `by` and keeps the holder in `holder`. `mode` is `lock` on
lock rows and absent on lease rows.

`state.fromVersion` and `state.toVersion` name the content versions of the
document before and after the commit. `state.seq` is the document sequence the
transition produced. `timing.releasedAt` and `timing.holdMillis` are present on
release and expiry; `timing.waitedMillis` measures how long the caller waited
before the grant.

An `expire` row names the detector in `by` and preserves the expired holder in
`holder`. A `release`, `shrink` or `expand` row names the holder in `holder`; a
`shrink` row lists the dropped names in `resources`, and an `expand` row lists
the added names in `resources`; both list the retained names in `remaining`.

## Commands

| Command | Purpose |
|---|---|
| `kudu init` | create `_leases` and the genesis document; refuses to overwrite |
| `kudu acquire` | acquire one lease or lock over a resource set |
| `kudu renew` | extend a lease, or send a lock heartbeat, using its holder token |
| `kudu release` | end a claim using its holder token |
| `kudu break` | break a lock with evidence, without acquiring it |
| `kudu shrink` | drop named resources from a lease using its holder token |
| `kudu expand` | add named resources to a lease using its holder token |
| `kudu verify` | report whether a lease currently holds the named resources |
| `kudu status` | show current leases, expiries and fences |
| `kudu history` | show recorded transitions for a day or range |
| `kudu explain` | show one lease's current view and full lifecycle |
| `kudu doctor` | check the document against the daily history |

Common flags:

- `--root PATH` (or `KUDU_ROOT`) is the mounted store root and is required.
- `--json` prints a stable JSON result.
- `--token-file PATH` writes (on acquire) or reads (on renew, release, shrink,
  expand) the holder token. Tokens are not accepted on the command line.

Lock flags:

- `--mode lock` selects lock semantics; the default is `lease`.
- `--suspect-after DURATION` sets the heartbeat window (default 15m, bounds 1m
  to 24h). It is refused in lease mode.
- `--reclaim LEASE_ID` asks to break the named suspect lock and acquire in one
  commit. `--evidence-kind` and `--evidence-detail` carry the proof. Reclaim is
  proof-only: `operator` evidence is refused there; use `kudu break` for a named
  operator decision.
- `kudu break --lease ID --evidence-kind KIND --evidence-detail TEXT
  --producer ACTOR [--reason TEXT]` breaks a lock without acquiring it. A held
  lock requires `--evidence-kind operator`; a suspect lock accepts any kind.

`kudu init` creates `_leases`; if the directory already exists without a
document, it refuses and requires an operator to resolve the partial state.
`kudu doctor` never repairs the document; `--fix` only appends recent rows that
are missing from their day file.

## Atomicity and contention

The document is the only authority. An operation reads it with its content
version, constructs the next document, and writes it back naming that version as
a precondition:

```sh
cat "$mount/_leases/@state"                 # read document and version
printf '%s\n' "$next" > "$mount/_leases/@state=$version"
```

Sassaby checks the precondition at open and again at commit, with the final
check and the atomic replacement under the store's mutation lock. If another
caller committed in between, the write fails with `ESTALE` and nothing changes.
Kudu re-reads, rebuilds and retries a bounded number of times.

Consequences:

- **A resource set is one transaction.** A lease that names several resources
  is granted in one commit; there is no partial hold and no lock-ordering
  deadlock.
- **Exactly one caller wins a contended resource.** The others receive a
  `DeniedError` naming each blocking claim, its holder, deadline (or suspect
  time) and fence.
- **The document is not held open for the life of a lease.** A lease is a
  record; only a read or a commit touches the file, for milliseconds.
- **History is a copy, not the authority.** The document write is authoritative;
  a failed history append is reported and the row remains in the recent window
  for `doctor --fix`.

The document uses one compare-and-swap target for all resources. Splitting it
into one file per resource would require a multi-file transaction and would
reintroduce partial holds; Sassaby serializes store operations in any case.

## Recorded identity

A holder records:

- `producer`, `subject`, `run`, `instance`: opaque strings chosen by the
  caller. Kudu assigns them no meaning.
- `labels`: optional opaque key/value metadata.
- `process`: host, PID, parent PID, UID, GID, kernel boot ID, process start
  ticks and executable, read from the operating system at acquisition.

PID alone is insufficient to identify a process across time. Boot ID plus start
ticks let a later reader distinguish this process from one that reused the PID.
After a reboot, the record is historical evidence, not a live proof. Kudu does
not authenticate a caller beyond this evidence and the holder token; a caller
that can write the mount can replace the document.

The holder token is returned once and never persisted. Only its SHA-256 hash is
stored. `renew` and `release` compare the presented token in constant time;
`verify`, `status`, `history` and `explain` never require it.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | success |
| `1` | unexpected error or doctor findings |
| `2` | usage error, invalid request or invalid resource |
| `3` | acquisition or reclaim denied because resources are held |
| `4` | claim not found (lease expired, or lock released or broken), or holder token mismatch |
| `5` | store unobservable, corrupt, contended, or not a mount |
| `6` | initialization conflict |

`verify` exits `0` for a positive result and `4` for a negative one; an
unreadable store exits `5`. The JSON result is printed in all three cases.

## Limits

- **Advisory.** Kudu coordinates cooperating callers. It cannot stop an
  uncooperative process from touching a resource or rewriting the mount.
  Enforcement belongs to the application that performs the protected work. A
  lock is only as strong as the holder's admission check: the holder must call
  `Verify` before writing and stop when the lock is no longer valid. Kudu
  cannot stop a paused process that resumes after its lock was broken.
- **Single-user mount.** Sassaby mounts are restricted to the mounting user.
  Every process that user runs can read the document; the holder token prevents
  accidental renewal or release by another caller, not deliberate tampering.
- **One live document.** If `_leases/@state` is lost or corrupted, every current
  lease is lost with it. Kudu refuses to recreate a document silently. The daily
  files are historical evidence, not current state; recovery is a deliberate
  operator action.
- **No scheduled reaping.** This version does not run a reaper and offers no
  manual sweep command. An expired lease is reported as expired and is removed
  by the next acquisition's commit. A lock is never removed by time: it is
  released by its holder or broken with evidence. No wait queue exists; a denied
  caller decides whether to retry.
- **No daemon.** Every caller uses the library or command line tool directly.
  The mounted store is the rendezvous; there is no service to keep alive.
- **Clock skew.** Timestamps are stamped by the committing process. `seq` is
  the ordering authority. Callers on different hosts should keep their clocks
  synchronized.
- **History retention is manual.** Daily files are append-only and are never
  deleted automatically. Long retention is a policy of not deleting them.
- **Linux and Sassaby only.** Kudu does not mount or create the store, and it
  does not work on a plain directory.

## Tests

```sh
go test -race ./...
go vet ./...
bash tests/check_headers.sh
bash tests/install_test.sh
```

A real temporary Sassaby mount is exercised when both `KUDU_FUSE_TEST=1` and a
`sassaby` executable are available:

```sh
KUDU_FUSE_TEST=1 SASSABY_BIN="$(command -v sassaby)" go test -race ./... -count=1
```

The mount tests create temporary mount and backing directories, unmount them
during cleanup, and never touch a user's store.

## Versioning and support

The module path is `github.com/ayode-institute/kudu`. The lease document and
history row formats are `kudu-lock/v1` and `kudu-history/v1`. A change to a
field's meaning requires a new format identifier. Everything in `cmd/` and the
exported package is supported; this is an initial implementation with no
long-term support series yet.

Report problems against the current `main`. `SECURITY.md` describes private
vulnerability reporting; `CONTRIBUTING.md` describes development checks.

## License

Kudu is licensed under the [MIT License](LICENSE). Source headers carry the
ĀYŌDÈ notice and `SPDX-License-Identifier: MIT`. `THIRD-PARTY-NOTICES.txt`
records dependency notices; the binary embeds both files and exposes them with
`kudu --license`.

## About ĀYŌDÈ

ĀYŌDÈ is a public benefit corporation dedicated to advancing youth through
opportunities in digital education. As part of that public mission, we develop our
internal tooling in the open and release it under the [MIT License](LICENSE), so
that what we build for our own programs can be inspected, reused and improved by
anyone.

This project is one of the components we have chosen to release; our educational
platform and client applications are proprietary. Learn more at
[ayode.institute](https://ayode.institute).
