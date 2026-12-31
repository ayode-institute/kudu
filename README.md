<!--
© 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
SPDX-License-Identifier: MIT

Licensed under the MIT License. See LICENSE in the repository root.
https://ayode.institute
-->

# Kudu

Kudu provides durable, auditable, long-held leases over named resources. A
lease can name several resources and is granted to one caller as a single
atomic transaction. The live lease document (`_leases/@state`) is stored as a
JSON Lines table in a mounted
[Sassaby](https://github.com/ayode-institute/sassaby) filesystem. Audit history
is written to append-only JSONL segments in a plain history directory selected
by `--history-dir` / `KUDU_HISTORY_DIR` (or `Options.HistoryDir`); legacy
Sassaby daily history tables remain readable for compatibility.

Kudu records, for every transition, the caller's opaque identity, the operating
system process that made the claim, the resources involved, the exact state
version the transition started from and produced, and the UTC time of the
commit. A later reader can therefore answer who held a resource, when the hold
began, how long it lasted, and why it ended.

![A greater kudu in Kruger National Park, South Africa](https://upload.wikimedia.org/wikipedia/commons/thumb/8/80/Greater_kudu_%28Tragelaphus_strepsiceros%29_male_Kruger.jpg/960px-Greater_kudu_%28Tragelaphus_strepsiceros%29_male_Kruger.jpg)

*A greater kudu (Tragelaphus strepsiceros) in Kruger National Park, South Africa. Photograph: Charles J. Sharp, CC BY-SA 4.0, via [Wikimedia Commons](https://commons.wikimedia.org/wiki/File:Greater_kudu_%28Tragelaphus_strepsiceros%29_male_Kruger.jpg).*

**Status: pre-1.0.** The library, command line tool and tests implement the
contract below. Read [Limits](#limits) before relying on it for valuable work.

## Contents

- [Concepts](#concepts)
- [Requirements](#requirements)
- [Build and install](#build-and-install)
- [Quick start](#quick-start)
- [Library](#library)
- [The lease document](#the-lease-document)
- [History](#history)
- [Transitions](#transitions)
- [The lease id is a capability](#the-lease-id-is-a-capability)
- [Commands](#commands)
- [Atomicity and contention](#atomicity-and-contention)
- [Recorded identity](#recorded-identity)
- [Exit codes](#exit-codes)
- [Limits](#limits)
- [Tests](#tests)
- [Versioning and support](#versioning-and-support)
- [License](#license)
- [About ĀYŌDÈ](#about-āyōdè)

## Concepts

A **resource** is an opaque, case-sensitive name chosen by the caller. Kudu
assigns no structure to it; `alpha`, `bravo` and `widget/1` are equally valid.
Resources are normalized by trimming surrounding whitespace, deduplicating,
sorting canonically, and refusing empty names, invalid UTF-8, or control
characters; labels refuse non-empty invalid UTF-8 keys, control characters in
keys, and oversized key+value totals.

A **lease** is one claim over one or more resources. A lease names a
**producer** (the caller's identity), an optional **subject**, **run** and
**instance**, an optional label map and free-form purpose, and the observed
process identity. The lease is granted all at once or not at all.

A **holder token** is generated at acquisition and returned once. Only its
SHA-256 hash is stored. Renewal, shrink, expansion and release require the token;
verification does not. The token is the capability that proves the caller still
owns the lease.

A **fence** is a per-resource counter incremented on every grant of that
resource. A later holder sees a higher fence than an earlier one, so a process
that resumes after its lease expired can be distinguished from the current
holder.

A lease has a **time to live**. The holder renews it before it expires. An
expired lease is treated as free and removed in an `Acquire`, `Enqueue`,
`Claim`, or `Expand` commit. There is no scheduled reaper: expired rows and provably dead
same-host lease-mode claims or queued tickets are cleaned lazily only inside an
`Acquire`, `Enqueue`, `Claim` or `Expand` commit. `Renew`, `Release`, `Break`,
`Shrink`, `RenewWait`, `CancelWait`, and all read operations (`Verify`, `Status`,
`Get`, `History`, `Explain`, `Doctor`) do not prune. An expired ticket stops
governing conflicts immediately even before physical removal.

A **queue ticket** is a pending request for a lease or lock over one or more
resources. Tickets are kept in FIFO order in the live document. An earlier
ticket blocks direct acquisitions and later tickets that share any resource;
disjoint resource sets proceed independently. A ticket carries its own holder
token (stored as a hash), the requester's `Process` identity, the normalized
resource set, the requested claim mode/lifetime, and its own renewable wait TTL.
A successful `Claim` removes the ticket and mints a fresh lease id, token and
fences; a ticket never transfers an existing lease. A waiter never preempts a
held lease.

A **lock** is the other mode of the same claim. It is bounded by its holder, not
by time: it stays held until released or broken. Time only makes it **suspect**.
A suspect lock still blocks every acquirer. Only proof of the holder's death, or
a named operator decision, may break it:

| Evidence | Meaning |
|---|---|
| `process-gone` | same host and boot with complete identity fields, the holder's PID is absent or a live PID has a different `StartTicks` (PID reuse) |
| `boot-changed` | same host, a different boot ID |
| `holder-stopped` | a caller's attestation that the holder's own liveness record says stopped; Kudu reads no such record, so it is never verified |
| `operator` | a named human decision |

Time passing is **not** evidence, and neither is unreachability: a partition
must not let a live writer lose its lock. `process-gone` and `boot-changed` are
verified by Kudu when the holder is on the same host; evidence from another
host is accepted as an unverified attestation (`Evidence.Verified` is omitted
from JSON when false) only where non-operator proof is allowed. A suspect lock
may be reclaimed with any non-operator proof kind; a held lock rejects unverified
proof with `ErrLockNotSuspect` and requires verified evidence or an `operator`
break. A **held** lock may be reclaimed only when the proof is verified — a
changed boot, or a PID that is gone or reused — so a crashed holder is recovered
at once without waiting out the window; a held lock whose proof cannot be
verified waits for its window or an operator break. A lock is exclusive, so
every resource it names must have capacity 1. It records
`suspectAfterSeconds`, `lastSeenAt` and `suspectAt`; `expiresAt` is the zero time
and `ttlSeconds` is `0`. A lock's persisted `status` is changed from `held` to
`suspect` by lock mutations (`Acquire`, `Renew`, `Release`, `Break`, `Shrink`,
`Expand`); queue mutations leave the persisted row `held`, while views still
compute `suspect` from `suspectAt`.

## Requirements

- Linux.
- Go 1.26 or newer to build from source.
- A mounted Sassaby store supporting whole-file version preconditions:
  `=TOKEN` (the table's content version) on a whole-file replacement. Kudu
  operates through the mounted filesystem and does not import Sassaby internals.
- A writable directory for append-only flat history segments (`--history-dir`,
  `KUDU_HISTORY_DIR` or `Options.HistoryDir`). If none is configured, Kudu
  retains the legacy Sassaby `@history-YYYYMMDD` behavior for compatibility.

Kudu does not mount the store. Mount one first with Sassaby, for example:

```sh
mkdir -p "$HOME/store-mount" "$HOME/store-backing" "$HOME/.kudu/history"
sassaby mount "$HOME/store-mount" --source "$HOME/store-backing"
export KUDU_HISTORY_DIR="$HOME/.kudu/history"
```

Mount permissions, host FUSE configuration and history-directory permissions
still apply. If several hosts share a store, point them at the same shared
history directory so their audit rows remain together.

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
the expiry (blank for a lock), and the holder token. Use `--token-file` to write
the token to a new `0600` file instead of printing it. The file is never
overwritten.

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

Every command accepts `--json` for a stable machine-readable result,
`--root` (or the `KUDU_ROOT` environment variable) and `--history-dir` (or
`KUDU_HISTORY_DIR`).

`acquire --json` returns an object with `lease` (the full lease record),
`token` (omitted when `--token-file` was used), `stateVersion`, `historyError`
when the history append failed, and `tokenFile` when `--token-file` was
used. A failed token-file write attempts compensating release of the
just-granted lease (a compensating-release failure is ignored) and fails the
command; an existing token file fails with an unexpected-error exit (`1`).
`verify --json` returns `leaseId`, `verified`, `reason`, `suspect`, `checkedAt`,
`stateSeq` and the `lease` view (`reason`, `suspect` and `lease` are omitted
when empty).

## Library

```go
client, err := kudu.OpenSassaby(root, kudu.Options{
    HistoryDir: "/path/to/kudu-history",
})
grant, err := client.Acquire(ctx, kudu.AcquireRequest{
    Resources: []string{"alpha", "bravo"},
    TTL:       15 * time.Minute,
    Holder:    kudu.HolderInput{Producer: "worker-1"},
})
verified, err := client.Verify(ctx, kudu.VerifyRequest{
    LeaseID:   grant.Lease.ID,
    Resources: []string{"alpha"},
})
```

`kudu.New(backend, options)` accepts an in-memory `Backend` for tests.
`Options.Now`, `Options.MaxRetries` (default 20) and `Options.OnHistoryError`
control the clock, contention retries and history failures. A stale CAS result
(`ErrStale`, including Sassaby `ESTALE` on a replaced version) is expected
contention: it is retried with capped exponential backoff plus randomized equal
jitter (`Options.RetryDelay`, default 10 ms; `Options.RetryMaxDelay`, default
250 ms), and only becomes `ErrContended` after the retry budget is exhausted.
`Options.HistoryDir` selects flat history storage; `Options.HistorySegmentMaxBytes`
and `Options.HistorySegmentMaxRows` override its segment limits (defaults: 8 MiB
and 10,000 rows). Leaving `HistoryDir` empty keeps the legacy Sassaby history
table behavior.

`Options.RecentLimit` sets the number of recent transitions kept in the live
document (1–1,024, default 32). Kudu also reads an optional configuration file
at `$XDG_CONFIG_HOME/kudu/config.json` (default `~/.config/kudu/config.json`;
a relative `XDG_CONFIG_HOME` or unset `HOME` is an error):

```json
{"recentLimit": 32}
```

The config file accepts only `recentLimit` (unknown fields, empty input, or
trailing content are refused). An absent file uses 32. The file is read and
validated even when `Options.RecentLimit` is explicitly set; after it validates,
the explicit `Options.RecentLimit` wins over the file value. `OpenSassaby`
refuses a malformed or out-of-range file; with `kudu.New`, the first ordinary
operation returns that error, while `Doctor` records it as a finding with
`OK=false` instead of returning an error. `Options.ConfigPath` overrides the
path for tests and embedders. The CLI exposes neither `--config` nor
`--recent-limit` and has no environment override. Older documents with up to
1,024 recent rows still load and are trimmed to the configured limit on the
next write.

Queue operations share the same holder input and options:

```go
ticket, err := client.Enqueue(ctx, kudu.EnqueueRequest{
    Resources:      []string{"alpha"},
    TTL:            15 * time.Minute,
    WaitTTL:        15 * time.Minute,
    IdempotencyKey: "worker-1-job-42",
    Holder:         kudu.HolderInput{Producer: "worker-1"},
})
claim, err := client.Claim(ctx, kudu.ClaimRequest{
    TicketID: ticket.Ticket.ID, Token: ticket.Token,
})
if !claim.Granted {
    // RenewWait before ticket.Ticket.ExpiresAt, then Claim again.
}
```

`EnqueueRequest` also accepts `Mode: ModeLock` and `SuspectAfter` for a lock
ticket; `Claim` then returns a lock with zero expiry and `SuspectAfterSeconds`.
`IdempotencyKey` reuses an active ticket with the same holder identity and key
(`EnqueueResult.Reused` is true and `Token` is omitted) until the ticket is
claimed or canceled; once consumed, the same key creates a new ticket. Lease and
wait TTLs default to 900 seconds when zero, and lock suspect windows default to
15 minutes. `EnqueueResult` carries `Ticket` (`WaitTicketView` with `Position`
and `Expired`), `Token` on creation and `Reused`; `ClaimResult` carries
`Granted`, `Lease`, `Token`, `Ticket`, `Blockers`, `WaitersAhead`,
`StateVersion` and `HistoryError`; ticket ids use
`tkt_<state seq+1>_<128-bit hex>`.

`RenewWait` extends the ticket's wait TTL (a zero TTL keeps the current wait
TTL); `CancelWait` removes it explicitly (default reason `"canceled"`). Unknown,
expired or token-mismatched ticket operations fail with `ErrWaitNotFound`,
`ErrWaitExpired` or `ErrWaitTokenMismatch`. Wait expiry and a provably dead
same-host requester are cleaned lazily in the same commit as `Acquire`,
`Enqueue`, `Claim` or `Expand` only: an absent PID, a PID-reused `StartTicks`
mismatch, or a changed `BootID` on the same host removes all of that process's
held `ModeLease` claims and queued tickets (including lock-mode queued tickets)
with a recorded reason (`process-gone`, `boot-changed` or `expired`).
Different-host or legacy entries with incomplete identity stay until their TTL
or explicit cancellation. Held `ModeLock` leases keep their explicit
`Break`/`Reclaim` evidence path and are never auto-reaped.

## The lease document

The live authority is `_leases/@state`, one JSON object. It is replaced as a
whole on every transition.

```json
{
  "format": "kudu-lock/v2",
  "seq": 2,
  "writeId": "w_…",
  "writtenAt": "2026-12-11T12:00:00Z",
  "writer": {"service":"kudu","version":"0.1.0","host":"alpha-host","pid":4242,"uid":1000,"gid":1000},
  "policy": {"defaultCapacity":1,"minTTLSeconds":60,"maxTTLSeconds":3600},
  "fences": [{"resource":"alpha","value":1},{"resource":"bravo","value":1}],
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
  "waiters": [
    {
      "ticketId": "tkt_…",
      "tokenHash": "sha256:…",
      "order": 2,
      "resources": ["alpha"],
      "holder": { … the requester holder and process … },
      "purpose": "…",
      "labels": {"phase":"prepare"},
      "idempotencyKey": "…",
      "leaseTtlSeconds": 900,
      "requestedAt": "2026-12-11T12:00:00Z",
      "enqueuedAt": "2026-12-11T12:00:00Z",
      "renewedAt": "2026-12-11T12:00:00Z",
      "expiresAt": "2026-12-11T12:15:00Z",
      "waitTtlSeconds": 900,
      "renewalCount": 0
    }
  ],
  "recent": [ … the last 32 transitions by default … ],
  "history": {}
}
```

- `policy.defaultCapacity` is the number of concurrent leases allowed per
  resource unless `policy.capacity` names a different value. This version
  initializes capacity to one and does not expose a policy command.
- `fences` persists the last grant counter for each resource ever granted.
- `fences`, and `policy.capacity` when it is set, are encoded as
  `[{"resource":…,"value":…}]` entry arrays, never as JSON objects, because a
  resource name may contain `/`.
- `waiters` holds the FIFO queue tickets. An empty queue is written as `[]`.
  Lease-mode tickets omit `mode`; lock-mode tickets carry `"mode": "lock"` and
  `suspectAfterSeconds` (and omit `leaseTtlSeconds`). `purpose`, `labels` and an
  optional `idempotencyKey` are ticket-level fields beside `holder`, not inside
  it. A lease carries `labels` both at top level and in `holder.labels`.
- A `waiters` entry with `"mode": "lease"` is not emitted by current writers.
- `recent` is a bounded copy of the most recent transitions (default 32,
  configurable), used by `status --recent` (`StatusRequest.IncludeRecent`) and
  to reconcile a failed history append. The history segments remain the durable
  audit history. At least the last transition is always kept because it is the
  state-to-history reconciliation anchor.
- `writer` identifies the process that committed the document, not necessarily
  the holder; it also records `bootId` and `startTicks` when available.
- The live document format is `kudu-lock/v2`; a v2 writer can read a legacy
  `kudu-lock/v1` document and upgrades it on the next write. Older Kudu clients
  refuse v2 rather than silently dropping `waiters`.
- One commit may record multiple transition rows (for example lazy prunes or
  suspect observations plus the operation, or a reclaim `break` plus `acquire`).
  Each row increments the transition `seq`; rows from the same commit share
  `state.fromVersion`, `state.toVersion` and `writeId`.

A lock row carries `expiresAt` as the zero time and `ttlSeconds` as `0`, and
adds:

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

The document is read and validated on every operation that loads it for reading
or mutation. A document whose format is unknown (an unsupported state), whose
leases exceed capacity, whose grants carry a fence ahead of its counter, whose
queued tickets have duplicate ids or non-canonical resources or invalid timing,
or whose recent window disagrees with its sequence is refused (the rest as
corrupt) rather than silently repaired. `Init` only checks existence/readability
of an existing `_leases/@state` on conflict, and `Doctor` converts load or
validation failures into findings rather than returning them as operation
errors.

## The lease id is a capability

`leaseId` is minted inside the acquiring transaction — `lse_<document seq>_<128
random bits>` — and written with the lease in the same compare-and-swap. The
store owns it: there is no request field that lets a caller choose one.

It is the *use* capability, not the *ownership* capability. The token proves
ownership and is required to renew, shrink, expand or release; the id alone lets
a process verify or read a lease, which is what a protected service needs.

- `Acquire` returns it once, beside the token.
- `Get(ctx, id)` returns the whole node — resources with fences, holder, labels,
  purpose and timings — for a caller that already knows the id.
- `Verify(ctx, VerifyRequest{LeaseID, Resources})` answers whether that lease
  currently holds them. A suspect lock still verifies: `verified` is true and
  `suspect` is true, so a holder must renew before its next write.
- `Status` does **not** enumerate lease or ticket ids: a listing returns holder
  summaries, the caller's own leases/tickets (`StatusRequest.Holder`) carry
  their ids, `StatusRequest.IncludeIDs` returns all of them for an operator,
  and a by-id query (`StatusRequest.LeaseID` or `StatusRequest.TicketID`) keeps
  that id. The CLI does not set `IncludeIDs`, so `kudu status` shows an id only
  when `--lease` or `--ticket` names it.
- No `LeaseView` carries `tokenHash`; the raw `Lease` returned by `Acquire`,
  `Claim`, `Renew`, `Release`, `Shrink`, `Expand` and `Break` does (the hash of
  the minted token, not the raw token). `Break` returns the raw removed lease to
  an actor that did not hold the token, and `Shrink` omits `Lease` when it ends
  the lease by dropping its last resource.

## History

When `HistoryDir` is configured, each transition is appended to a flat JSONL
segment named `@history-YYYYMMDD-NNNN.jsonl` under that directory, where the day
is the UTC date of the transition's commit time. Segments start at `0001` for
each day and rotate when adding the next row would exceed the byte limit
(default 8 MiB, only when the current segment is non-empty; a single row larger
than the limit is still written whole) or when the row limit (default 10,000
rows) is reached. A UTC day change starts a new segment series for the new day. Segments are written
with `O_APPEND` and one `fsync` per row under a directory lock; an append never
reads, copies, hashes or rewrites an existing segment.

Small bookkeeping files live beside the segments: `.history.lock` serializes
appends across processes, and `.history-YYYYMMDD.state` caches the active
segment's byte/row counts. If that state file is lost or stale, Kudu starts a
new segment after the newest existing segment for that day rather than reading
the old one; a transition still goes to the day it committed in even if the
append reaches disk after midnight.

When no `HistoryDir` is configured, Kudu writes legacy Sassaby daily history
tables to `_leases/@history-YYYYMMDD`. In either mode, existing legacy Sassaby
daily tables remain readable and are merged with flat segments by `history`,
`explain` and `doctor`; this is the compatibility/migration path and requires no
rewrite of old files. New rows are written only to the configured destination.

This version performs no retention or deletion. The `history` block in the
document records `retentionDays`, `oldestRetainedDay` (format `YYYYMMDD`),
`lastRetentionAt` and `lastRetentionBy` for a future retention command; no
retention API or command exists and nothing is removed automatically. `doctor`
checks that the history files contain the transitions still present in the
recent window, that sequence numbers are not duplicated or gapped, that history
does not run ahead of or end before the state sequence, that history files are
readable, and that `_leases` contains no unexpected entries; it is read-only
and does not prune waiters. `doctor --fix` re-appends a recent row that is
missing from its destination and day. Load and validation errors are reported as
findings (`OK=false`), not returned as a Go error.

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
  "holder": { … },
  "purpose": "…",
  "labels": {"phase":"prepare"},
  "timing": {
    "requestedAt": "2026-12-11T12:00:00Z",
    "acquiredAt": "2026-12-11T12:00:00Z",
    "expiresAt": "2026-12-11T12:15:00Z",
    "ttlSeconds": 900
  },
  "state": {
    "seq": 2,
    "writeId": "w_…",
    "fromVersion": "…",
    "toVersion": "…"
  },
  "fence": [{"resource":"alpha","value":1},{"resource":"bravo","value":1}]
}
```

`op` is one of:

| Operation | Meaning |
|---|---|
| `genesis` | the document was initialized |
| `acquire` | a lease was granted, either directly or from a queued `ticketId` |
| `enqueue` | a queue ticket was created |
| `renew` | a lease expiry or queued ticket wait TTL was extended, or a lock heartbeat was sent |
| `release` | a lease ended, including by shrinking its last resource |
| `shrink` | named resources were dropped from a lease |
| `expand` | named resources were added to a held lease |
| `expire` | an expired lease or ticket was removed, or a lease/ticket of a provably dead process was reaped |
| `cancel` | a queued ticket was canceled explicitly |
| `suspect` | a lock's heartbeat window passed; it still blocks |
| `break` | a lock was broken with evidence and removed |

A `break` row carries `evidence` and names the breaker in `by`; a `suspect` row
names the observer in `by` and keeps the holder in `holder`. `mode` is `lock` on
lock rows and absent on lease rows.

`state.fromVersion` and `state.toVersion` name the content versions of the
document before and after the commit; `fromVersion` is omitted for genesis.
`state.seq` is the document sequence the transition produced, and a single
commit may emit several rows for lazy prunes, suspect observations or a reclaim
`break`+`acquire`, each with its own `seq` and the same version pair/write id.
`timing.releasedAt` and `timing.holdMillis` are present on release, break and
expiry where applicable: ticket expiry/cancel rows carry `releasedAt` and
`waitedMillis` but no `holdMillis`; break rows carry `releasedAt` and
`holdMillis`; a non-terminal shrink row also sets `releasedAt`.
`timing.waitedMillis` measures how long a claim waited from the ticket's
`requestedAt` (and ticket expiry/cancel measure from `enqueuedAt`), and is
omitted when zero.

An `expire` row names the detector in `by`, preserves the removed holder in
`holder`, and records `reason` one of `expired`, `process-gone` or
`boot-changed`. A lease row carries `leaseId`; a ticket row carries `ticketId`.
A claim's `acquire` row carries both, and `timing.waitedMillis` measures from
`requestedAt`. A `cancel` row carries the ticket id and the cancellation reason.
A `release`, `shrink` or `expand` row names the holder in `holder`; a `shrink`
row lists the dropped names in `resources` and the kept names in `remaining`;
an `expand` row lists the added names in `resources` and every resource the
lease holds after the expansion, the added names included, in `remaining`.

## Commands

| Command | Purpose |
|---|---|
| `kudu init` | create `_leases` and the genesis document; refuses to overwrite |
| `kudu acquire` | acquire one lease or lock over a resource set, or refuse with queue-required behind an overlapping ticket |
| `kudu renew` | extend a lease, or send a lock heartbeat, using its holder token |
| `kudu release` | end a claim using its holder token |
| `kudu break` | break a lock with evidence, without acquiring it |
| `kudu shrink` | drop named resources from a lease using its holder token |
| `kudu expand` | add named resources to a lease using its holder token |
| `kudu verify` | report whether a lease currently holds the named resources |
| `kudu status` | show current leases/locks, state and expiries (fences in `--json` per lease; `--recent` in JSON) |
| `kudu history` | show recorded transitions for a day or range |
| `kudu explain` | show one lease's current view, full lifecycle and, for a live lock, its reclaim guidance (historical break evidence is in JSON transitions) |
| `kudu doctor` | check the document against its history |

Common flags:

- `--root PATH` (or `KUDU_ROOT`) is the mounted store root and is required.
- `--history-dir PATH` (or `KUDU_HISTORY_DIR`) selects the append-only flat
  history directory. If omitted, legacy Sassaby history tables are used.
- `--json` prints a stable JSON result.
- `--token-file PATH` writes (on acquire) or reads (on renew, release, shrink,
  expand) the holder token. Tokens are not accepted on the command line; an
  existing token file is never overwritten.
- `kudu acquire --run`, `--instance` add holder identity fields; default lease
  TTL is 15m and default lock suspect window is 15m. `kudu renew --ttl 0`
  keeps the current TTL.
- `kudu status` accepts `--resource`, `--lease`, `--ticket` and `--recent`, and
  shows the queue after the leases. `--recent` includes the recent window only
  in `--json` output; plain output omits state sequence, policy and fences, and
  fences appear only per lease in JSON `resources[].fence`. `--lease`
  suppresses waiters and `--ticket` suppresses leases.
- `kudu history` accepts `--day`, `--since`, `--until`, `--resource`, `--lease`,
  `--ticket`, `--subject` and `--limit`; with no range it defaults to today
  (an `--until` bound alone selects up to that day).
- `kudu explain LEASE_ID` takes the lease id as a positional argument. For a
  live lock it shows reclaim guidance (the evidence kinds that would be
  accepted), not historical proof; recorded break evidence is in the JSON
  transitions and is not printed by the plain transition table.
- `--version`, `version`, `help` and no-argument usage exit `0`.
- `--ttl` is refused in lock mode; a lock heartbeat renews itself. Queue
  operations are a library API: use `Enqueue`, `Claim`, `RenewWait` and
  `CancelWait` from the long-lived process that owns the request.

Lock flags:

- `--mode lock` selects lock semantics; the default is `lease`.
- `--suspect-after DURATION` sets the heartbeat window (default 15m, bounds 1m
  to 24h). It is refused in lease mode.
- `--reclaim LEASE_ID` asks to break a suspect lock, or a held lock whose
  evidence Kudu can verify itself, and acquire in one commit. It requires the
  named lock to hold at least one requested resource. `--evidence-kind` and
  `--evidence-detail` carry the proof. Reclaim is proof-only: `operator` evidence
  is refused there; use `kudu break` for a named operator decision.
- `kudu break --lease ID --evidence-kind KIND --evidence-detail TEXT
  --producer ACTOR [--subject SUBJECT] [--reason TEXT]` breaks a lock without
  acquiring it. A held lock requires `--evidence-kind operator`; a suspect lock
  accepts any kind.

`kudu init` creates `_leases`; if the directory already exists without a
document, it refuses and requires an operator to resolve the partial state.
`kudu doctor` never repairs the document; `--fix` only appends recent rows that
are missing from their history destination for that row's UTC day.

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
- **Exactly one caller wins a contended resource.** `Acquire` (including
  reclaim) and `Expand` first reject with a `QueueRequiredError`
  (`ErrQueueRequired`) when an active overlapping queue ticket exists, even if a
  held lease or lock also blocks the resource; they must enqueue rather than
  bypass FIFO. With no overlapping ticket, direct acquisitions behind a held
  claim receive a `DeniedError` naming each blocker. A queued `Claim` returns a
  non-error pending result while an earlier overlapping ticket or a held claim
  blocks it. Held leases are never preempted.
- **The document is not held open for the life of a lease.** A lease is a
  record; only a read or a commit touches the file, for milliseconds.
- **History is a copy, not the authority.** The document write is authoritative;
  a failed history append is reported and the row remains in the bounded recent
  window for `doctor --fix` only until evicted by later transitions (or the
  configured `recentLimit`); evicted failed rows cannot be recovered by
  `doctor`.

The document uses one compare-and-swap target for all resources. Splitting it
into one file per resource would require a multi-file transaction and would
reintroduce partial holds; Sassaby serializes mutations per table, but a
transaction across resources would still need a cross-table commit.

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
stored. `renew`, `release`, `shrink` and `expand` compare the presented token in
constant time; queued `Claim`, `RenewWait` and `CancelWait` compare the ticket
token the same way. `verify`, `status`, `history` and `explain` never require a
token.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | success (including `--help`, `--version`, `version`, and no-argument usage) |
| `1` | unexpected error or doctor findings (including a corrupt or unreadable document reported by `kudu doctor`, and an `os.Stat` failure on an absent/unstatable root) |
| `2` | invalid request or invalid resource, or an unknown subcommand |
| `3` | denied or queue-required behind a queued ticket (`ErrDenied`, `ErrQueueRequired`), reclaim refused (`ErrReclaim`), or lock not suspect/unverified proof (`ErrLockNotSuspect`) |
| `4` | lease or ticket not found/expired/released/broken, or holder/ticket token mismatch |
| `5` | store unobservable, corrupt, contended, or not a mount; history/read/not-found errors (`ErrHistory`, `ErrNotFound`) |
| `6` | initialization conflict |

`verify` exits `0` for a positive result and `4` for a negative one; a
non-directory or non-FUSE store, corrupt/unsupported/contended document, or a
history error exits `5`, while an `os.Stat` failure on an absent/unstatable root
follows the unexpected-error path (exit `1`). The JSON result is printed for the
positive and negative results; an unreadable store prints the error instead of
JSON. `history` and `explain` print collected results before exiting `5` on
`ErrHistory`. A flag-parse error (unknown flag or malformed value) exits `1`.

## Limits

- **Advisory.** Kudu coordinates cooperating callers. It cannot stop an
  uncooperative process from touching a resource or rewriting the mount.
  Enforcement belongs to the application that performs the protected work. A
  lock is only as strong as the holder's admission check: the holder must call
  `Verify` before writing and stop when the lock is no longer valid. A suspect
  lock still verifies (`verified: true`, `suspect: true`), so a holder must renew
  when `suspect` is set before its next write. Kudu cannot stop a paused process
  that resumes after its lock was broken.
- **Single-user mount.** Sassaby mounts are restricted to the mounting user.
  Every process that user runs can read the document; the holder token prevents
  accidental renewal or release by another caller, not deliberate tampering.
- **One live document.** If `_leases/@state` is lost or corrupted, every current
  lease is lost with it. Kudu refuses to recreate a document silently. History
  segments are historical evidence, not current state; recovery is a deliberate
  operator action.
- **No scheduled reaping.** This version does not run a reaper and offers no
  manual sweep command. An expired lease is reported as expired and is removed
  lazily only by a later `Acquire`, `Enqueue`, `Claim` or `Expand` commit; reads
  and other mutations do not prune. A held lock is never removed by time: it is
  released by its holder or broken with evidence, and held `ModeLock` leases are
  never auto-reaped. A queued ticket (including a lock-mode ticket) is renewable
  with `RenewWait` rather than an absolute deadline; a silent ticket expires and
  stops governing conflicts immediately, then is removed lazily by the next
  `Acquire`/`Enqueue`/`Claim`/`Expand`. Same-host process death with complete
  identity is cleaned lazily in that commit. There is no background reaper or
  continuous scan.
- **Queue fairness is strict FIFO.** An earlier pending ticket blocks a later
  ticket or direct acquisition for any shared resource; disjoint resource sets
  proceed independently. There is no aging, priority or preemption in this
  version. Wait TTL exists to remove silent waiters, not to evict a live waiter
  that is still renewing.
- **No daemon.** Every caller uses the library or command line tool directly.
  The mounted store is the rendezvous; there is no service to keep alive. A
  lease created by a CLI invocation is not removed merely because that process
  exits: it remains visible until its TTL expires or a later
  `Acquire`/`Enqueue`/`Claim`/`Expand` prunes it as `process-gone` (provided the
  recorded process identity is complete). Use the library from a long-lived
  process when a lease or queued ticket must survive across operations. Lock
  leases persist until explicitly released, broken, or reclaimed.
- **Clock skew.** Timestamps are stamped by the committing process. `seq` is
  the ordering authority. Callers on different hosts should keep their clocks
  synchronized.
- **Explicit bounds.** One claim names at most 128 resources; a resource name is
  at most 1,024 bytes; purpose 4,096; each holder identity field 1,024; labels
  8,192; break evidence detail 2,048. A lease TTL and wait TTL are each 60–3,600
  seconds; the live recent window is 1–1,024 transitions (default 32). History
  queries read the requested range from available files; no day-span cap is
  enforced in this version.
- **History retention is manual.** Flat segments and legacy daily files are
  append-only and are never deleted automatically. Long retention is a policy of
  not deleting them. Flat segment rotation bounds individual files, not the
  total per-day or total history size.
- **Linux and Sassaby only.** Kudu does not mount or create the store, and it
  does not work without a mounted Sassaby store for the live document.

## Tests

```sh
go test -race ./...
go vet ./...
bash tests/check_headers.sh
bash tests/install_test.sh
```

A real temporary Sassaby mount is exercised when `KUDU_FUSE_TEST=1`, a `sassaby`
executable, an accessible `/dev/fuse` and `fusermount3` are available (Linux
only):

```sh
KUDU_FUSE_TEST=1 SASSABY_BIN="$(command -v sassaby)" go test -race ./... -count=1
```

The mount tests create temporary mount and backing directories, unmount them
during cleanup, and never touch a user's store.

## Versioning and support

The module path is `github.com/ayode-institute/kudu`. The live lease document
format is `kudu-lock/v2` (readers also accept legacy `kudu-lock/v1` and upgrade
it on write), and history rows are `kudu-history/v1`. A change to a field's
meaning requires a new format identifier. Everything in `cmd/` and the
exported package is supported; this is an initial implementation with no
long-term support series yet.

Report problems against the current `main`. `SECURITY.md` describes private
vulnerability reporting; `CONTRIBUTING.md` describes how to prepare a pull
request. `make check` and `make test` (or the commands under [Tests](#tests)) are
the development checks.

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
