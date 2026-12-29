// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import "time"

const (
	// StateFormat is the format identifier of the live document. Version 2
	// adds the queued-ticket list, which older writers would drop silently; an
	// older client refuses this format instead of overwriting the queue.
	StateFormat = "kudu-lock/v2"
	// legacyStateFormat is the pre-queue live document format. A v2 writer
	// reads it, keeps every valid row, and upgrades it on its next write.
	legacyStateFormat = "kudu-lock/v1"
	// HistoryFormat is the format identifier of one history row.
	HistoryFormat = "kudu-history/v1"
	// Version is the library version written into the document and rows.
	Version = "0.1.0"

	// DefaultTTLSeconds is the default lease lifetime.
	DefaultTTLSeconds = 900
	// MinTTLSeconds is the shortest accepted lease lifetime.
	MinTTLSeconds = 60
	// MaxTTLSeconds is the longest accepted lease lifetime per renewal.
	MaxTTLSeconds = 3600

	// ModeLease is the default claim: its lifetime is bounded by ExpiresAt and
	// an expired lease no longer blocks.
	ModeLease = "lease"
	// ModeLock is a claim held until released or broken: time only makes it
	// suspect, never free.
	ModeLock = "lock"

	// DefaultSuspectAfter is how long a lock may go unheard before it is
	// suspect. A suspect lock still blocks; only evidence can break it.
	DefaultSuspectAfter = 15 * time.Minute
	// MinSuspectAfter is the shortest accepted suspect window.
	MinSuspectAfter = time.Minute
	// MaxSuspectAfter is the longest accepted suspect window per heartbeat.
	MaxSuspectAfter = 24 * time.Hour

	// DefaultRecentLimit is the transition window kept in the live document
	// when neither Options.RecentLimit nor ~/.config/kudu/config.json sets one.
	DefaultRecentLimit = 32
	// MinRecentLimit is the smallest accepted recent transition window.
	MinRecentLimit = 1
	// MaxRecentLimit is the largest accepted recent transition window. It also
	// bounds legacy documents, which are trimmed on their next write.
	MaxRecentLimit = 1024
	// RecentLimit is the historical name of the default recent window.
	// Deprecated: use DefaultRecentLimit, Options.RecentLimit or config.json.
	RecentLimit = DefaultRecentLimit
	// MaxResources bounds the number of resources one lease may name.
	MaxResources = 128
	// MaxResourceBytes bounds one resource name.
	MaxResourceBytes = 1024
	// MaxPurposeBytes bounds the free-form purpose text.
	MaxPurposeBytes = 4096
	// MaxIdentityBytes bounds one opaque identity field.
	MaxIdentityBytes = 1024
	// MaxLabelsBytes bounds the opaque label map of one holder.
	MaxLabelsBytes = 8192
	// MaxEvidenceBytes bounds the free-form detail on a break.
	MaxEvidenceBytes = 2048
)

// Evidence kinds accepted by Break and Reclaim. Only proof of the holder's
// death may break a lock automatically; an operator decision is the one
// deliberate exception. Time passing is not evidence.
const (
	EvidenceProcessGone   = "process-gone"
	EvidenceBootChanged   = "boot-changed"
	EvidenceHolderStopped = "holder-stopped"
	EvidenceOperator      = "operator"
)

// Removal reasons recorded on expire and cancel transitions.
const (
	ReasonExpired  = "expired"
	ReasonCanceled = "canceled"
)

// Process is the operating-system identity of a caller, recorded at the time
// of a claim or queued request. PID, boot ID and process start ticks together
// allow a later reader to distinguish this process from a later process that
// reused the PID.
type Process struct {
	Host       string `json:"host,omitempty"`
	PID        int    `json:"pid"`
	PPID       int    `json:"ppid,omitempty"`
	UID        uint32 `json:"uid"`
	GID        uint32 `json:"gid"`
	BootID     string `json:"bootId,omitempty"`
	StartTicks uint64 `json:"startTicks,omitempty"`
	Executable string `json:"executable,omitempty"`
}

// Holder identifies the caller that acquired a lease. Producer, Subject, Run
// and Instance are opaque labels chosen by the caller; Labels carries any
// additional caller-defined metadata. The package assigns no meaning to them.
type Holder struct {
	Producer string            `json:"producer,omitempty"`
	Subject  string            `json:"subject,omitempty"`
	Run      string            `json:"run,omitempty"`
	Instance string            `json:"instance,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	Process  Process           `json:"process"`
}

// By identifies an actor that detected or caused a transition without holding
// the lease, such as the acquirer that evicted an expired lease.
type By struct {
	Producer string  `json:"producer,omitempty"`
	Subject  string  `json:"subject,omitempty"`
	Reason   string  `json:"reason,omitempty"`
	Process  Process `json:"process"`
}

// Writer is the identity of the process that committed one document write.
type Writer struct {
	Service    string `json:"service"`
	Version    string `json:"version"`
	Host       string `json:"host,omitempty"`
	PID        int    `json:"pid"`
	UID        uint32 `json:"uid"`
	GID        uint32 `json:"gid"`
	BootID     string `json:"bootId,omitempty"`
	StartTicks uint64 `json:"startTicks,omitempty"`
}

// ResourceGrant records when one resource was granted to a lease and the
// fence value that orders this grant against every later grant of the same
// resource.
type ResourceGrant struct {
	Resource  string    `json:"resource"`
	GrantedAt time.Time `json:"grantedAt"`
	Fence     uint64    `json:"fence"`
}

// Lease is one held claim over one or more resources.
type Lease struct {
	ID           string            `json:"leaseId"`
	TokenHash    string            `json:"tokenHash"`
	Resources    []ResourceGrant   `json:"resources"`
	Status       string            `json:"status"`
	Holder       Holder            `json:"holder"`
	Purpose      string            `json:"purpose,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	RequestedAt  time.Time         `json:"requestedAt"`
	AcquiredAt   time.Time         `json:"acquiredAt"`
	RenewedAt    time.Time         `json:"renewedAt"`
	ExpiresAt    time.Time         `json:"expiresAt"`
	TTLSeconds   int               `json:"ttlSeconds"`
	RenewalCount uint64            `json:"renewalCount"`
	// Mode is empty for a lease written before modes existed, and reads as
	// ModeLease. A lock carries ModeLock and uses the suspect window instead of
	// ExpiresAt.
	Mode                string    `json:"mode,omitempty"`
	SuspectAfterSeconds int       `json:"suspectAfterSeconds,omitempty"`
	LastSeenAt          time.Time `json:"lastSeenAt,omitzero"`
	SuspectAt           time.Time `json:"suspectAt,omitzero"`
}

// Timing is the recorded schedule of one transition.
type Timing struct {
	RequestedAt  time.Time `json:"requestedAt,omitzero"`
	AcquiredAt   time.Time `json:"acquiredAt,omitzero"`
	RenewedAt    time.Time `json:"renewedAt,omitzero"`
	ExpiresAt    time.Time `json:"expiresAt,omitzero"`
	LastSeenAt   time.Time `json:"lastSeenAt,omitzero"`
	SuspectAt    time.Time `json:"suspectAt,omitzero"`
	ReleasedAt   time.Time `json:"releasedAt,omitzero"`
	TTLSeconds   int       `json:"ttlSeconds,omitempty"`
	WaitedMillis int64     `json:"waitedMillis,omitempty"`
	HoldMillis   int64     `json:"holdMillis,omitempty"`
}

// StateRef ties one transition to the document write that committed it.
type StateRef struct {
	Seq         uint64 `json:"seq"`
	WriteID     string `json:"writeId,omitempty"`
	FromVersion string `json:"fromVersion,omitempty"`
	ToVersion   string `json:"toVersion,omitempty"`
}

// Transition is one history row. Op is one of genesis, acquire, renew,
// release, shrink, expand, expire, suspect, break, enqueue or cancel.
// A queued ticket is named by TicketID; a claim records both the ticket and
// the lease minted from it.
type Transition struct {
	Format    string            `json:"format"`
	Seq       uint64            `json:"seq"`
	TS        time.Time         `json:"ts"`
	Op        string            `json:"op"`
	Mode      string            `json:"mode,omitempty"`
	LeaseID   string            `json:"leaseId,omitempty"`
	TicketID  string            `json:"ticketId,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	Resources []string          `json:"resources,omitempty"`
	Remaining []string          `json:"remaining,omitempty"`
	Holder    *Holder           `json:"holder,omitempty"`
	Purpose   string            `json:"purpose,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	Timing    Timing            `json:"timing,omitzero"`
	StateRef  StateRef          `json:"state,omitzero"`
	Fence     Fences            `json:"fence,omitempty"`
	By        *By               `json:"by,omitempty"`
	Evidence  *Evidence         `json:"evidence,omitempty"`
}

// WaitTicket is one queued acquisition request. It carries the requester's
// Process identity, the normalized resource set, the requested claim mode and
// lifetime, and a renewable wait TTL. Only the holder token (stored as a hash)
// can renew, cancel or claim it; a successful claim mints a fresh lease.
type WaitTicket struct {
	ID                  string            `json:"ticketId"`
	TokenHash           string            `json:"tokenHash"`
	Order               uint64            `json:"order"`
	Resources           []string          `json:"resources"`
	Holder              Holder            `json:"holder"`
	Purpose             string            `json:"purpose,omitempty"`
	Labels              map[string]string `json:"labels,omitempty"`
	Mode                string            `json:"mode,omitempty"`
	LeaseTTLSeconds     int               `json:"leaseTtlSeconds,omitempty"`
	SuspectAfterSeconds int               `json:"suspectAfterSeconds,omitempty"`
	RequestedAt         time.Time         `json:"requestedAt"`
	EnqueuedAt          time.Time         `json:"enqueuedAt"`
	RenewedAt           time.Time         `json:"renewedAt"`
	ExpiresAt           time.Time         `json:"expiresAt"`
	WaitTTLSeconds      int               `json:"waitTtlSeconds"`
	RenewalCount        uint64            `json:"renewalCount"`
	IdempotencyKey      string            `json:"idempotencyKey,omitempty"`
}

// WaitTicketView is a ticket with its current FIFO position and validity,
// without its token hash.
type WaitTicketView struct {
	WaitTicket
	Position int  `json:"position"`
	Expired  bool `json:"expired"`
}

// Policy bounds lifetimes and sets per-resource capacity.
type Policy struct {
	DefaultCapacity int      `json:"defaultCapacity"`
	Capacity        Capacity `json:"capacity,omitempty"`
	MinTTLSeconds   int      `json:"minTTLSeconds"`
	MaxTTLSeconds   int      `json:"maxTTLSeconds"`
}

// HistoryPolicy records the caller's retention intent. No retention is
// performed automatically.
type HistoryPolicy struct {
	RetentionDays     int       `json:"retentionDays,omitempty"`
	OldestRetainedDay string    `json:"oldestRetainedDay,omitempty"`
	LastRetentionAt   time.Time `json:"lastRetentionAt,omitzero"`
	LastRetentionBy   *By       `json:"lastRetentionBy,omitempty"`
}

// State is the live document. It is the authority for current leases.
type State struct {
	Format    string        `json:"format"`
	Seq       uint64        `json:"seq"`
	WriteID   string        `json:"writeId"`
	WrittenAt time.Time     `json:"writtenAt"`
	Writer    Writer        `json:"writer"`
	Policy    Policy        `json:"policy"`
	Fences    Fences        `json:"fences,omitempty"`
	Leases    []Lease       `json:"leases"`
	Waiters   []WaitTicket  `json:"waiters"`
	Recent    []Transition  `json:"recent"`
	History   HistoryPolicy `json:"history"`
}

// LeaseView is a lease with its validity at the time it was read.
type LeaseView struct {
	Lease
	Valid            bool  `json:"valid"`
	Expired          bool  `json:"expired"`
	Suspect          bool  `json:"suspect,omitempty"`
	RemainingSeconds int64 `json:"remainingSeconds"`
}

// Status is the current document and its leases.
type Status struct {
	Format    string           `json:"format"`
	Seq       uint64           `json:"seq"`
	WriteID   string           `json:"writeId"`
	WrittenAt time.Time        `json:"writtenAt"`
	Policy    Policy           `json:"policy"`
	History   HistoryPolicy    `json:"history"`
	Leases    []LeaseView      `json:"leases"`
	Waiters   []WaitTicketView `json:"waiters"`
	Recent    []Transition     `json:"recent,omitempty"`
}

// VerifyResult answers whether a lease currently holds the requested resources.
// A negative result is not an error. Suspect is true for a lock that has gone
// unheard past its window: it still holds, but the holder must renew before
// writing.
type VerifyResult struct {
	LeaseID   string     `json:"leaseId"`
	Verified  bool       `json:"verified"`
	Suspect   bool       `json:"suspect,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	Lease     *LeaseView `json:"lease,omitempty"`
	CheckedAt time.Time  `json:"checkedAt"`
	StateSeq  uint64     `json:"stateSeq"`
}

// Grant is the result of a successful acquisition. Token is shown once and is
// never persisted by the store.
type Grant struct {
	Lease        Lease  `json:"lease"`
	Token        string `json:"token,omitempty"`
	StateVersion string `json:"stateVersion"`
	HistoryError string `json:"historyError,omitempty"`
}

// HistoryFile describes one flat history segment or legacy Sassaby daily table.
type HistoryFile struct {
	Day      string `json:"day"`
	File     string `json:"file"`
	Rows     int    `json:"rows"`
	FirstSeq uint64 `json:"firstSeq,omitempty"`
	LastSeq  uint64 `json:"lastSeq,omitempty"`
	Version  string `json:"version,omitempty"`
}

// DoctorReport is the result of a consistency check.
type DoctorReport struct {
	OK             bool          `json:"ok"`
	StateSeq       uint64        `json:"stateSeq,omitempty"`
	Leases         int           `json:"leases"`
	Expired        int           `json:"expired"`
	Suspect        int           `json:"suspect,omitempty"`
	Waiters        int           `json:"waiters,omitempty"`
	ExpiredWaiters int           `json:"expiredWaiters,omitempty"`
	History        []HistoryFile `json:"history,omitempty"`
	Missing        []uint64      `json:"missingSeqs,omitempty"`
	Fixed          int           `json:"fixed,omitempty"`
	Findings       []string      `json:"findings,omitempty"`
}

// ReclaimView says whether a lease may be reclaimed and what evidence would be
// accepted. It is derived, never stored.
type ReclaimView struct {
	Allowed  bool     `json:"allowed"`
	Evidence []string `json:"evidence,omitempty"`
	Reason   string   `json:"reason,omitempty"`
}

// Explanation is one lease's full recorded lifecycle.
type Explanation struct {
	LeaseID     string       `json:"leaseId"`
	Lease       *LeaseView   `json:"lease,omitempty"`
	Reclaim     *ReclaimView `json:"reclaim,omitempty"`
	Transitions []Transition `json:"transitions"`
}
