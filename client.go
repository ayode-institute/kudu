// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"strings"
	"time"
)

const (
	leaseDir  = "_leases"
	statePath = leaseDir + "/@state"

	defaultMaxRetries    = 20
	defaultRetryDelay    = 10 * time.Millisecond
	defaultRetryMaxDelay = 250 * time.Millisecond
)

// Options configures a Client. Zero values select defaults.
type Options struct {
	// Now supplies the current time. Tests use it to advance past a lease TTL.
	Now func() time.Time
	// Rand supplies randomness for lease identifiers, holder tokens and
	// retry-jitter offsets.
	Rand io.Reader
	// MaxRetries bounds compare-and-swap retries on contention.
	MaxRetries int
	// RetryDelay is the base delay between retries. Retries use capped
	// exponential backoff with equal jitter: each attempt waits between half
	// and all of the current exponential ceiling.
	RetryDelay time.Duration
	// RetryMaxDelay bounds the exponential backoff between retries. Zero
	// selects the default (250 ms). A value below RetryDelay caps the first
	// backoff at RetryMaxDelay.
	RetryMaxDelay time.Duration
	// Service and Version are recorded as the writer identity.
	Service string
	Version string
	// Process overrides the observed calling process. Leave zero to observe it.
	Process Process
	// HistoryDir selects a plain directory for append-only flat history
	// segments. When empty, Kudu keeps using legacy Sassaby history tables.
	// New callers should set HistoryDir; legacy Sassaby history remains
	// readable when it is set.
	HistoryDir string
	// HistorySegmentMaxBytes and HistorySegmentMaxRows bound one flat history
	// segment. Zero selects the defaults (8 MiB and 10,000 rows). A UTC day
	// change always starts a new segment for that day.
	HistorySegmentMaxBytes int64
	HistorySegmentMaxRows  int
	// OnHistoryError receives a failed history append. The state write is
	// authoritative; the row remains in the recent window for reconciliation.
	OnHistoryError func(error)
	// RecentLimit bounds the transition window kept in the live document.
	// Zero reads $XDG_CONFIG_HOME/kudu/config.json (default ~/.config/kudu/config.json;
	// default 32).
	RecentLimit int
	// ConfigPath overrides the default config path. Tests and embedders use
	// it to isolate configuration; zero selects the default path.
	ConfigPath string
}

// Client reads and writes one lease document and its daily history.
type Client struct {
	backend     Backend
	history     *flatHistory
	opts        Options
	recentLimit int
	configErr   error
}

// OpenSassaby opens a Client rooted at a mounted Sassaby filesystem. A
// malformed or out-of-range config file is refused here.
func OpenSassaby(root string, opts Options) (*Client, error) {
	recentLimit, err := resolveRecentLimit(opts)
	if err != nil {
		return nil, err
	}
	backend, err := newSassabyBackend(root)
	if err != nil {
		return nil, err
	}
	return newClient(backend, opts, recentLimit, nil), nil
}

// New opens a Client over an arbitrary Backend. Configuration is resolved the
// same way as OpenSassaby; an invalid config is returned by the first
// operation because New has no error return.
func New(backend Backend, opts Options) *Client {
	recentLimit, configErr := resolveRecentLimit(opts)
	if recentLimit == 0 {
		recentLimit = DefaultRecentLimit
	}
	return newClient(backend, opts, recentLimit, configErr)
}

func newClient(backend Backend, opts Options, recentLimit int, configErr error) *Client {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = defaultMaxRetries
	}
	if opts.RetryDelay <= 0 {
		opts.RetryDelay = defaultRetryDelay
	}
	if opts.RetryMaxDelay <= 0 {
		opts.RetryMaxDelay = defaultRetryMaxDelay
	}
	if opts.Service == "" {
		opts.Service = "kudu"
	}
	if opts.Version == "" {
		opts.Version = Version
	}
	if recentLimit <= 0 {
		recentLimit = DefaultRecentLimit
	}
	client := &Client{backend: backend, opts: opts, recentLimit: recentLimit, configErr: configErr}
	if dir := strings.TrimSpace(opts.HistoryDir); dir != "" {
		client.history = newFlatHistory(dir, opts.HistorySegmentMaxBytes, opts.HistorySegmentMaxRows)
	}
	return client
}

// HolderInput is the caller-supplied part of a holder identity. Producer is
// required; every other field is opaque metadata chosen by the caller.
type HolderInput struct {
	Producer string
	Subject  string
	Run      string
	Instance string
	Labels   map[string]string
	Process  *Process
}

// AcquireRequest asks for exclusive access to a resource set.
type AcquireRequest struct {
	Resources []string
	// Mode is ModeLease (default) or ModeLock.
	Mode string
	// TTL is the lease lifetime. It is refused in lock mode.
	TTL time.Duration
	// SuspectAfter is the lock heartbeat window. It is refused in lease mode.
	SuspectAfter time.Duration
	// Reclaim asks to break the named suspect lock and acquire in one commit.
	// It is only valid in lock mode.
	Reclaim     *Reclaim
	Holder      HolderInput
	Purpose     string
	Labels      map[string]string
	RequestedAt time.Time
}

// Evidence is the proof a caller offers for breaking a lock. Time passing is
// not evidence; only the holder's death, its own stopped verdict, or a named
// operator decision is. Verified records whether Kudu could check the claim
// itself; an attestation from another host is recorded, not rejected.
type Evidence struct {
	Kind     string    `json:"kind"`
	Detail   string    `json:"detail,omitempty"`
	Verified bool      `json:"verified,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// Reclaim names the suspect lock a caller believes it may replace. Kudu checks
// that the named lease is the blocker and is suspect before breaking it, and
// breaks and grants in one compare-and-swap.
type Reclaim struct {
	LeaseID  string   `json:"leaseId"`
	Evidence Evidence `json:"evidence"`
}

// BreakRequest ends a lock without acquiring it. A held lock may be broken only
// with operator evidence; a suspect lock may be broken with any valid evidence.
type BreakRequest struct {
	LeaseID  string
	Evidence Evidence
	By       HolderInput
	Reason   string
}

// BreakResult is the outcome of a break.
type BreakResult struct {
	Lease        Lease     `json:"lease"`
	BrokenAt     time.Time `json:"brokenAt"`
	HoldMillis   int64     `json:"holdMillis"`
	StateVersion string    `json:"stateVersion"`
	HistoryError string    `json:"historyError,omitempty"`
}

// RenewRequest extends a held lease.
type RenewRequest struct {
	LeaseID string
	Token   string
	TTL     time.Duration
}

// RenewResult is the outcome of a renewal.
type RenewResult struct {
	Lease        Lease  `json:"lease"`
	StateVersion string `json:"stateVersion"`
	HistoryError string `json:"historyError,omitempty"`
}

// ReleaseRequest ends a held lease.
type ReleaseRequest struct {
	LeaseID string
	Token   string
}

// ReleaseResult is the outcome of a release.
type ReleaseResult struct {
	Lease        Lease     `json:"lease"`
	ReleasedAt   time.Time `json:"releasedAt"`
	HoldMillis   int64     `json:"holdMillis"`
	StateVersion string    `json:"stateVersion"`
	HistoryError string    `json:"historyError,omitempty"`
}

// ShrinkRequest drops resources from a held lease.
type ShrinkRequest struct {
	LeaseID   string
	Token     string
	Resources []string
}

// ShrinkResult is the outcome of a shrink.
type ShrinkResult struct {
	Lease        *Lease `json:"lease,omitempty"`
	Released     bool   `json:"released"`
	StateVersion string `json:"stateVersion"`
	HistoryError string `json:"historyError,omitempty"`
}

// ExpandRequest adds resources to a held lease.
type ExpandRequest struct {
	LeaseID   string
	Token     string
	Resources []string
}

// ExpandResult is the outcome of an expansion. Added is the resources the call
// added; a request whose resources were all already held adds nothing.
type ExpandResult struct {
	Lease        Lease    `json:"lease"`
	Added        []string `json:"added,omitempty"`
	StateVersion string   `json:"stateVersion"`
	HistoryError string   `json:"historyError,omitempty"`
}

// VerifyRequest asks whether a lease currently holds a resource set.
type VerifyRequest struct {
	LeaseID   string
	Resources []string
}

// StatusRequest filters the current document.
type StatusRequest struct {
	Resources     []string
	LeaseID       string
	TicketID      string
	IncludeRecent bool
	// IncludeIDs returns every matching lease id. Off by default: an id is a
	// bearer capability handed out at creation, so a listing anyone can read
	// must not enumerate them.
	IncludeIDs bool
	// Holder, when set, always carries the ids of that holder's own leases, so a
	// holder can find and manage the leases it created without IncludeIDs.
	Holder *HolderMatch
}

// HolderMatch selects leases by holder identity. Run is optional; an empty Run
// matches every run of the producer.
type HolderMatch struct {
	Producer string
	Run      string
}

func (m *HolderMatch) matches(holder Holder) bool {
	if m == nil {
		return false
	}
	if m.Producer != "" && holder.Producer != m.Producer {
		return false
	}
	if m.Run != "" && holder.Run != m.Run {
		return false
	}
	return m.Producer != "" || m.Run != ""
}

// HistoryRequest filters the retained daily history.
type HistoryRequest struct {
	Day       time.Time
	Since     time.Time
	Until     time.Time
	Resources []string
	LeaseID   string
	TicketID  string
	Subject   string
	Limit     int
}

// DoctorOptions configures a consistency check.
type DoctorOptions struct {
	// Fix appends recent transitions that are absent from the daily history.
	Fix bool
}

type updateOutcome struct {
	State      *State
	Version    string
	Rows       []Transition
	HistoryErr error
}

func (c *Client) now() time.Time { return c.opts.Now().UTC() }

func (c *Client) random() io.Reader {
	if c.opts.Rand != nil {
		return c.opts.Rand
	}
	return rand.Reader
}

func (c *Client) process() Process {
	p := c.opts.Process
	if p.PID == 0 && p.Host == "" && p.UID == 0 && p.GID == 0 {
		return currentProcess()
	}
	current := currentProcess()
	if p.Host == "" {
		p.Host = current.Host
	}
	if p.PID == 0 {
		p.PID = current.PID
	}
	if p.UID == 0 {
		p.UID = current.UID
	}
	if p.GID == 0 {
		p.GID = current.GID
	}
	if p.BootID == "" {
		p.BootID = current.BootID
	}
	if p.StartTicks == 0 {
		p.StartTicks = current.StartTicks
	}
	if p.Executable == "" {
		p.Executable = current.Executable
	}
	return p
}

func (c *Client) writer() Writer {
	p := c.process()
	return Writer{
		Service:    c.opts.Service,
		Version:    c.opts.Version,
		Host:       p.Host,
		PID:        p.PID,
		UID:        p.UID,
		GID:        p.GID,
		BootID:     p.BootID,
		StartTicks: p.StartTicks,
	}
}

func (c *Client) randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(c.random(), b); err != nil {
		panic("kudu: random source failed: " + err.Error())
	}
	return b
}

func (c *Client) newID(prefix string, n int) string {
	return prefix + "_" + hex.EncodeToString(c.randomBytes(n))
}

// mintLeaseID returns an id the store owns. It is minted inside the acquiring
// transaction, carries the document sequence it will be written into, and is
// checked against the leases already present — the id is a bearer capability, so
// it is never accepted from a caller.
func (c *Client) mintLeaseID(st *State) string {
	for {
		candidate := fmt.Sprintf("lse_%d_%s", st.Seq+1, hex.EncodeToString(c.randomBytes(16)))
		taken := false
		for _, lease := range st.Leases {
			if lease.ID == candidate {
				taken = true
				break
			}
		}
		if !taken {
			return candidate
		}
	}
}

func (c *Client) newToken() string {
	b := make([]byte, 32)
	if _, err := io.ReadFull(c.random(), b); err != nil {
		panic("kudu: random source failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func tokenMatches(hash, token string) bool {
	if hash == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hash), []byte(hashToken(token))) == 1
}

func (c *Client) load() (*State, string, error) {
	if c.configErr != nil {
		return nil, "", c.configErr
	}
	data, version, err := c.backend.ReadTable(statePath)
	if err != nil {
		return nil, "", err
	}
	st, err := decodeState(data)
	if err != nil {
		return nil, "", err
	}
	if err := validateState(st, c.now()); err != nil {
		return nil, "", err
	}
	return st, version, nil
}

// retryDelay returns the wait before the given retry attempt: a capped
// exponential backoff with equal jitter in [ceiling/2, ceiling]. The jitter
// keeps contenders from retrying in lockstep after a stale CAS conflict.
func (c *Client) retryDelay(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	maxDelay := c.opts.RetryMaxDelay
	ceiling := c.opts.RetryDelay
	if ceiling > maxDelay {
		ceiling = maxDelay
	}
	for i := 1; i < attempt && ceiling < maxDelay; i++ {
		if ceiling > maxDelay/2 {
			ceiling = maxDelay
			break
		}
		ceiling *= 2
	}
	if ceiling > maxDelay {
		ceiling = maxDelay
	}
	if ceiling <= 0 {
		return 0
	}
	half := ceiling / 2
	if half <= 0 {
		return ceiling
	}
	var raw [8]byte
	if _, err := io.ReadFull(c.random(), raw[:]); err != nil {
		panic("kudu: random source failed: " + err.Error())
	}
	value := uint64(raw[0]) | uint64(raw[1])<<8 | uint64(raw[2])<<16 | uint64(raw[3])<<24 |
		uint64(raw[4])<<32 | uint64(raw[5])<<40 | uint64(raw[6])<<48 | uint64(raw[7])<<56
	offset := time.Duration(value % uint64(half+1))
	return half + offset
}

func (c *Client) update(ctx context.Context, mutate func(*State, string, time.Time) ([]Transition, error)) (updateOutcome, error) {
	var last error
	for attempt := 0; attempt <= c.opts.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return updateOutcome{}, err
		}
		if attempt > 0 {
			timer := time.NewTimer(c.retryDelay(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return updateOutcome{}, ctx.Err()
			case <-timer.C:
			}
		}
		st, version, err := c.load()
		if err != nil {
			return updateOutcome{}, err
		}
		now := c.now()
		st.WriteID = c.newID("w", 8)
		rows, mutateErr := mutate(st, version, now)
		if len(rows) == 0 {
			if mutateErr != nil {
				return updateOutcome{}, mutateErr
			}
			return updateOutcome{State: st, Version: version}, nil
		}
		st.Format = StateFormat
		st.WrittenAt = now
		st.Writer = c.writer()
		data, err := encodeState(st)
		if err != nil {
			return updateOutcome{}, err
		}
		newVersion, casErr := c.backend.CAS(statePath, version, data)
		if casErr != nil {
			if errors.Is(casErr, ErrStale) {
				last = casErr
				continue
			}
			current, currentVersion, readErr := c.load()
			if readErr == nil && current.WriteID == st.WriteID {
				newVersion = currentVersion
				casErr = nil
			}
		}
		if casErr != nil {
			return updateOutcome{}, casErr
		}
		for i := range rows {
			rows[i].StateRef.ToVersion = newVersion
		}
		for i := range st.Recent {
			if st.Recent[i].StateRef.WriteID == st.WriteID {
				st.Recent[i].StateRef.ToVersion = newVersion
			}
		}
		historyErr := c.appendTransitions(rows)
		if historyErr != nil && c.opts.OnHistoryError != nil {
			c.opts.OnHistoryError(historyErr)
		}
		outcome := updateOutcome{State: st, Version: newVersion, Rows: rows, HistoryErr: historyErr}
		if mutateErr != nil {
			return outcome, mutateErr
		}
		return outcome, nil
	}
	if last == nil {
		last = ErrStale
	}
	return updateOutcome{}, fmt.Errorf("%w: %v", ErrContended, last)
}

// Init creates the lease directory and a genesis document. It refuses to
// overwrite an existing document.
func (c *Client) Init(ctx context.Context) (State, error) {
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	if c.configErr != nil {
		return State{}, c.configErr
	}
	if err := c.backend.Mkdir(leaseDir); err != nil {
		if errors.Is(err, fs.ErrExist) {
			_, _, readErr := c.backend.ReadTable(statePath)
			switch {
			case readErr == nil:
				return State{}, ErrAlreadyInitialized
			case errors.Is(readErr, ErrNotFound):
				return State{}, ErrIncompleteInit
			default:
				return State{}, readErr
			}
		}
		return State{}, err
	}
	now := c.now()
	st := &State{
		Format:    StateFormat,
		WriteID:   c.newID("w", 8),
		WrittenAt: now,
		Writer:    c.writer(),
		Policy:    defaultPolicy(),
		Fences:    Fences{},
		Leases:    []Lease{},
		Waiters:   []WaitTicket{},
		Recent:    []Transition{},
		History:   HistoryPolicy{},
	}
	c.addTransition(st, "", Transition{
		TS: now,
		Op: "genesis",
		By: &By{Producer: "kudu-init", Process: c.process()},
	})
	data, err := encodeState(st)
	if err != nil {
		return State{}, err
	}
	version, err := c.backend.Create(statePath, data)
	if err != nil {
		return State{}, err
	}
	st.Recent[0].StateRef.ToVersion = version
	if err := c.appendTransitions([]Transition{st.Recent[0]}); err != nil {
		if c.opts.OnHistoryError != nil {
			c.opts.OnHistoryError(err)
		}
	}
	return *st, nil
}

// Acquire grants a claim over the whole resource set, or reports the claims that
// block it. A lease is freed by expiry; a lock is freed only by release or by a
// reclaim that proves its holder gone. Expired leases are evicted in the same
// commit.
func (c *Client) Acquire(ctx context.Context, req AcquireRequest) (Grant, error) {
	resources, err := NormalizeResources(req.Resources)
	if err != nil {
		return Grant{}, err
	}
	mode, err := normalizeMode(req.Mode)
	if err != nil {
		return Grant{}, err
	}
	if mode == ModeLease && req.SuspectAfter != 0 {
		return Grant{}, fmt.Errorf("%w: a suspect window is only valid in lock mode", ErrInvalidRequest)
	}
	if mode == ModeLock && req.TTL != 0 {
		return Grant{}, fmt.Errorf("%w: lock mode takes a suspect window, not a ttl", ErrInvalidRequest)
	}
	if req.Reclaim != nil && mode != ModeLock {
		return Grant{}, fmt.Errorf("%w: reclaim is only valid in lock mode", ErrInvalidRequest)
	}
	if req.TTL < 0 {
		return Grant{}, fmt.Errorf("%w: ttl must not be negative", ErrInvalidRequest)
	}
	var reclaim Evidence
	if req.Reclaim != nil {
		if strings.TrimSpace(req.Reclaim.LeaseID) == "" {
			return Grant{}, fmt.Errorf("%w: reclaim needs the suspect lease id", ErrInvalidRequest)
		}
		reclaim, err = normalizeEvidence(req.Reclaim.Evidence)
		if err != nil {
			return Grant{}, err
		}
		if reclaim.Kind == EvidenceOperator {
			return Grant{}, fmt.Errorf("%w: reclaim is proof-only; use Break for an operator decision", ErrInvalidRequest)
		}
	}
	holder, err := c.buildHolder(req.Holder)
	if err != nil {
		return Grant{}, err
	}
	if err := validateText("purpose", req.Purpose, MaxPurposeBytes); err != nil {
		return Grant{}, err
	}
	labels, err := normalizeLabels(req.Labels)
	if err != nil {
		return Grant{}, err
	}
	if labels == nil {
		labels = holder.Labels
	}
	ttlSeconds := 0
	suspect := 0
	if mode == ModeLock {
		suspect, err = suspectSeconds(req.SuspectAfter)
		if err != nil {
			return Grant{}, err
		}
	} else if req.TTL != 0 {
		ttlSeconds, err = leaseTTLSeconds(req.TTL)
		if err != nil {
			return Grant{}, err
		}
	}
	rowMode := ""
	if mode == ModeLock {
		rowMode = ModeLock
	}
	var grant *Grant
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		rows := c.pruneClaims(st, from, now, holder)
		rows = append(rows, c.observeLocks(st, from, now)...)
		if blocking := overlappingWaitTicketViews(st, resources, now); len(blocking) > 0 {
			return rows, &QueueRequiredError{Waiters: blocking}
		}
		seconds := ttlSeconds
		if mode == ModeLock {
			for _, resource := range resources {
				if st.Policy.capacity(resource) != 1 {
					return nil, fmt.Errorf("%w: lock resource %q has capacity %d; a lock is exclusive",
						ErrInvalidRequest, resource, st.Policy.capacity(resource))
				}
			}
		} else {
			if seconds == 0 {
				seconds = DefaultTTLSeconds
			}
			if err := st.Policy.checkTTL(seconds); err != nil {
				return nil, err
			}
		}
		if req.Reclaim != nil {
			target := st.lease(req.Reclaim.LeaseID)
			if target == nil {
				return rows, fmt.Errorf("%w: %s is not held", ErrReclaim, req.Reclaim.LeaseID)
			}
			if leaseMode(*target) != ModeLock {
				return rows, fmt.Errorf("%w: %s is a lease, not a lock", ErrReclaim, req.Reclaim.LeaseID)
			}
			verified := verifyEvidence(reclaim.Kind, target.Holder.Process, c.process())
			if target.Status != "suspect" && !verified {
				return rows, fmt.Errorf("%w: %s is %s and the evidence is not verified; only a suspect lock or verified proof may be reclaimed",
					ErrLockNotSuspect, req.Reclaim.LeaseID, target.Status)
			}
			blocked := false
			for _, resource := range resources {
				if hasResource(target.Resources, resource) {
					blocked = true
					break
				}
			}
			if !blocked {
				return rows, fmt.Errorf("%w: %s holds none of the requested resources", ErrReclaim, req.Reclaim.LeaseID)
			}
			if others := blockersForExcept(st, resources, target.ID, now); len(others) > 0 {
				return rows, &DeniedError{Blockers: others}
			}
			evidence := reclaim
			if evidence.At.IsZero() || evidence.At.After(now) {
				evidence.At = now
			}
			removed := st.removeLease(target.ID)
			if removed == nil {
				return rows, fmt.Errorf("%w: %s is not held", ErrReclaim, req.Reclaim.LeaseID)
			}
			evidence.Verified = verified
			row := Transition{
				TS:        now,
				Op:        "break",
				Mode:      ModeLock,
				LeaseID:   removed.ID,
				Resources: resourceNames(removed.Resources),
				Holder:    &removed.Holder,
				Purpose:   removed.Purpose,
				Labels:    removed.Labels,
				Timing: Timing{
					AcquiredAt: removed.AcquiredAt,
					LastSeenAt: removed.LastSeenAt,
					SuspectAt:  removed.SuspectAt,
					ReleasedAt: now,
					HoldMillis: elapsedMillis(now, removed.AcquiredAt),
				},
				Fence:    fencesFor(removed.Resources),
				By:       byFor(holder, "reclaim: "+evidence.Kind),
				Evidence: &evidence,
			}
			rows = append(rows, c.addTransition(st, from, row))
		} else if blockers := blockersFor(st, resources, now); len(blockers) > 0 {
			return rows, &DeniedError{Blockers: blockers}
		}
		requestedAt := req.RequestedAt
		if requestedAt.IsZero() {
			requestedAt = now
		} else {
			requestedAt = requestedAt.UTC()
		}
		waited := now.Sub(requestedAt).Milliseconds()
		if waited < 0 {
			waited = 0
		}
		if st.Fences == nil {
			st.Fences = Fences{}
		}
		fences := make(Fences, len(resources))
		grants := make([]ResourceGrant, 0, len(resources))
		for _, resource := range resources {
			st.Fences[resource]++
			fences[resource] = st.Fences[resource]
			grants = append(grants, ResourceGrant{Resource: resource, GrantedAt: now, Fence: st.Fences[resource]})
		}
		token := c.newToken()
		lease := Lease{
			ID:           c.mintLeaseID(st),
			TokenHash:    hashToken(token),
			Resources:    grants,
			Status:       "held",
			Holder:       holder,
			Purpose:      req.Purpose,
			Labels:       labels,
			RequestedAt:  requestedAt,
			AcquiredAt:   now,
			RenewedAt:    now,
			RenewalCount: 0,
			Mode:         rowMode,
		}
		timing := Timing{
			RequestedAt:  requestedAt,
			AcquiredAt:   now,
			WaitedMillis: waited,
		}
		if mode == ModeLock {
			lease.SuspectAfterSeconds = suspect
			lease.LastSeenAt = now
			lease.SuspectAt = now.Add(time.Duration(suspect) * time.Second)
			timing.LastSeenAt = lease.LastSeenAt
			timing.SuspectAt = lease.SuspectAt
		} else {
			lease.ExpiresAt = now.Add(time.Duration(seconds) * time.Second)
			lease.TTLSeconds = seconds
			timing.ExpiresAt = lease.ExpiresAt
			timing.TTLSeconds = seconds
		}
		st.Leases = append(st.Leases, lease)
		row := Transition{
			TS:        now,
			Op:        "acquire",
			Mode:      rowMode,
			LeaseID:   lease.ID,
			Resources: resources,
			Holder:    &lease.Holder,
			Purpose:   lease.Purpose,
			Labels:    lease.Labels,
			Timing:    timing,
			Fence:     fences,
		}
		rows = append(rows, c.addTransition(st, from, row))
		grant = &Grant{Lease: lease, Token: token}
		return rows, nil
	})
	if err != nil {
		return Grant{}, err
	}
	if grant == nil {
		return Grant{}, fmt.Errorf("%w: acquisition produced no grant", ErrContended)
	}
	if lease := outcome.State.lease(grant.Lease.ID); lease != nil {
		grant.Lease = *lease
	}
	grant.StateVersion = outcome.Version
	if outcome.HistoryErr != nil {
		grant.HistoryError = outcome.HistoryErr.Error()
	}
	return *grant, nil
}

// Renew extends a lease that the token proves the caller holds.
func (c *Client) Renew(ctx context.Context, req RenewRequest) (RenewResult, error) {
	if strings.TrimSpace(req.LeaseID) == "" || req.Token == "" {
		return RenewResult{}, fmt.Errorf("%w: lease id and token are required", ErrInvalidRequest)
	}
	if req.TTL < 0 {
		return RenewResult{}, fmt.Errorf("%w: ttl must not be negative", ErrInvalidRequest)
	}
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		rows := c.observeLocks(st, from, now)
		lease := st.lease(req.LeaseID)
		if lease == nil {
			return nil, ErrLeaseNotFound
		}
		if !tokenMatches(lease.TokenHash, req.Token) {
			return nil, ErrTokenMismatch
		}
		if leaseMode(*lease) == ModeLock {
			if req.TTL != 0 {
				return nil, fmt.Errorf("%w: lock mode renews the heartbeat, not a ttl", ErrInvalidRequest)
			}
			lease.RenewedAt = now
			lease.LastSeenAt = now
			lease.SuspectAt = now.Add(time.Duration(lease.SuspectAfterSeconds) * time.Second)
			lease.Status = "held"
			lease.RenewalCount++
			row := Transition{
				TS:        now,
				Op:        "renew",
				Mode:      ModeLock,
				LeaseID:   lease.ID,
				Resources: resourceNames(lease.Resources),
				Holder:    &lease.Holder,
				Purpose:   lease.Purpose,
				Labels:    lease.Labels,
				Timing: Timing{
					AcquiredAt: lease.AcquiredAt,
					RenewedAt:  lease.RenewedAt,
					LastSeenAt: lease.LastSeenAt,
					SuspectAt:  lease.SuspectAt,
				},
				Fence: fencesFor(lease.Resources),
			}
			return append(rows, c.addTransition(st, from, row)), nil
		}
		if !lease.ExpiresAt.After(now) {
			return nil, ErrLeaseExpired
		}
		seconds := lease.TTLSeconds
		if req.TTL > 0 {
			var err error
			seconds, err = leaseTTLSeconds(req.TTL)
			if err != nil {
				return nil, err
			}
		}
		if err := st.Policy.checkTTL(seconds); err != nil {
			return nil, err
		}
		lease.RenewedAt = now
		lease.TTLSeconds = seconds
		lease.ExpiresAt = now.Add(time.Duration(seconds) * time.Second)
		lease.RenewalCount++
		row := Transition{
			TS:        now,
			Op:        "renew",
			LeaseID:   lease.ID,
			Resources: resourceNames(lease.Resources),
			Holder:    &lease.Holder,
			Purpose:   lease.Purpose,
			Labels:    lease.Labels,
			Timing: Timing{
				AcquiredAt: lease.AcquiredAt,
				RenewedAt:  lease.RenewedAt,
				ExpiresAt:  lease.ExpiresAt,
				TTLSeconds: seconds,
			},
			Fence: fencesFor(lease.Resources),
		}
		return append(rows, c.addTransition(st, from, row)), nil
	})
	if err != nil {
		return RenewResult{}, err
	}
	result := RenewResult{StateVersion: outcome.Version}
	if lease := outcome.State.lease(req.LeaseID); lease != nil {
		result.Lease = *lease
	}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	return result, nil
}

// Release ends a lease that the token proves the caller holds.
func (c *Client) Release(ctx context.Context, req ReleaseRequest) (ReleaseResult, error) {
	if strings.TrimSpace(req.LeaseID) == "" || req.Token == "" {
		return ReleaseResult{}, fmt.Errorf("%w: lease id and token are required", ErrInvalidRequest)
	}
	var released *Lease
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		rows := c.observeLocks(st, from, now)
		lease := st.lease(req.LeaseID)
		if lease == nil {
			return nil, ErrLeaseNotFound
		}
		if !tokenMatches(lease.TokenHash, req.Token) {
			return nil, ErrTokenMismatch
		}
		if leaseMode(*lease) != ModeLock && !lease.ExpiresAt.After(now) {
			return nil, ErrLeaseExpired
		}
		removed := st.removeLease(req.LeaseID)
		if removed == nil {
			return nil, ErrLeaseNotFound
		}
		released = removed
		hold := elapsedMillis(now, removed.AcquiredAt)
		row := Transition{
			TS:        now,
			Op:        "release",
			Mode:      modeLabel(*removed),
			LeaseID:   removed.ID,
			Resources: resourceNames(removed.Resources),
			Holder:    &removed.Holder,
			Purpose:   removed.Purpose,
			Labels:    removed.Labels,
			Timing: Timing{
				AcquiredAt: removed.AcquiredAt,
				ExpiresAt:  removed.ExpiresAt,
				LastSeenAt: removed.LastSeenAt,
				SuspectAt:  removed.SuspectAt,
				ReleasedAt: now,
				TTLSeconds: removed.TTLSeconds,
				HoldMillis: hold,
			},
			Fence: fencesFor(removed.Resources),
		}
		return append(rows, c.addTransition(st, from, row)), nil
	})
	if err != nil {
		return ReleaseResult{}, err
	}
	result := ReleaseResult{StateVersion: outcome.Version}
	if released != nil {
		result.Lease = *released
	}
	if len(outcome.Rows) > 0 {
		row := outcome.Rows[len(outcome.Rows)-1]
		result.ReleasedAt = row.Timing.ReleasedAt
		result.HoldMillis = row.Timing.HoldMillis
	}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	return result, nil
}

// Break ends a lock without acquiring it. A suspect lock may be broken with any
// valid evidence; a held lock only with a named operator decision. The break is
// recorded with the actor and the evidence that justified it.
func (c *Client) Break(ctx context.Context, req BreakRequest) (BreakResult, error) {
	if strings.TrimSpace(req.LeaseID) == "" {
		return BreakResult{}, fmt.Errorf("%w: lease id is required", ErrInvalidRequest)
	}
	evidence, err := normalizeEvidence(req.Evidence)
	if err != nil {
		return BreakResult{}, err
	}
	actor, err := c.buildHolder(req.By)
	if err != nil {
		return BreakResult{}, err
	}
	if err := validateText("reason", req.Reason, MaxPurposeBytes); err != nil {
		return BreakResult{}, err
	}
	var broken *Lease
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		rows := c.observeLocks(st, from, now)
		lease := st.lease(req.LeaseID)
		if lease == nil {
			return nil, ErrLeaseNotFound
		}
		if leaseMode(*lease) != ModeLock {
			return nil, fmt.Errorf("%w: %s is a lease, not a lock", ErrReclaim, req.LeaseID)
		}
		if lease.Status != "suspect" && evidence.Kind != EvidenceOperator {
			return nil, fmt.Errorf("%w: %s is held; only operator evidence may break it", ErrLockNotSuspect, req.LeaseID)
		}
		if evidence.At.IsZero() || evidence.At.After(now) {
			evidence.At = now
		}
		removed := st.removeLease(req.LeaseID)
		if removed == nil {
			return nil, ErrLeaseNotFound
		}
		broken = removed
		evidence.Verified = verifyEvidence(evidence.Kind, removed.Holder.Process, c.process())
		reason := req.Reason
		if reason == "" {
			reason = "break: " + evidence.Kind
		}
		row := Transition{
			TS:        now,
			Op:        "break",
			Mode:      ModeLock,
			LeaseID:   removed.ID,
			Resources: resourceNames(removed.Resources),
			Holder:    &removed.Holder,
			Purpose:   removed.Purpose,
			Labels:    removed.Labels,
			Timing: Timing{
				AcquiredAt: removed.AcquiredAt,
				LastSeenAt: removed.LastSeenAt,
				SuspectAt:  removed.SuspectAt,
				ReleasedAt: now,
				HoldMillis: elapsedMillis(now, removed.AcquiredAt),
			},
			Fence:    fencesFor(removed.Resources),
			By:       &By{Producer: actor.Producer, Subject: actor.Subject, Reason: reason, Process: actor.Process},
			Evidence: &evidence,
		}
		return append(rows, c.addTransition(st, from, row)), nil
	})
	if err != nil {
		return BreakResult{}, err
	}
	result := BreakResult{StateVersion: outcome.Version}
	if broken != nil {
		result.Lease = *broken
	}
	if len(outcome.Rows) > 0 {
		row := outcome.Rows[len(outcome.Rows)-1]
		result.BrokenAt = row.Timing.ReleasedAt
		result.HoldMillis = row.Timing.HoldMillis
	}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	return result, nil
}

// Shrink drops the named resources from a lease. Dropping the last resource
// ends the lease.
func (c *Client) Shrink(ctx context.Context, req ShrinkRequest) (ShrinkResult, error) {
	if strings.TrimSpace(req.LeaseID) == "" || req.Token == "" {
		return ShrinkResult{}, fmt.Errorf("%w: lease id and token are required", ErrInvalidRequest)
	}
	drop, err := NormalizeResources(req.Resources)
	if err != nil {
		return ShrinkResult{}, err
	}
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		rows := c.observeLocks(st, from, now)
		lease := st.lease(req.LeaseID)
		if lease == nil {
			return nil, ErrLeaseNotFound
		}
		if !tokenMatches(lease.TokenHash, req.Token) {
			return nil, ErrTokenMismatch
		}
		if leaseMode(*lease) != ModeLock && !lease.ExpiresAt.After(now) {
			return nil, ErrLeaseExpired
		}
		held := make(map[string]bool, len(lease.Resources))
		for _, grant := range lease.Resources {
			held[grant.Resource] = true
		}
		for _, resource := range drop {
			if !held[resource] {
				return nil, fmt.Errorf("%w: resource %q is not held by %s", ErrInvalidRequest, resource, lease.ID)
			}
		}
		dropped := make(map[string]bool, len(drop))
		for _, resource := range drop {
			dropped[resource] = true
		}
		keep := make([]ResourceGrant, 0, len(lease.Resources))
		for _, grant := range lease.Resources {
			if !dropped[grant.Resource] {
				keep = append(keep, grant)
			}
		}
		fences := fencesFor(lease.Resources)
		if len(keep) == 0 {
			removed := *lease
			hold := elapsedMillis(now, removed.AcquiredAt)
			st.removeLease(removed.ID)
			row := Transition{
				TS:        now,
				Op:        "release",
				Mode:      modeLabel(removed),
				LeaseID:   removed.ID,
				Resources: drop,
				Holder:    &removed.Holder,
				Purpose:   removed.Purpose,
				Labels:    removed.Labels,
				Timing: Timing{
					AcquiredAt: removed.AcquiredAt,
					ExpiresAt:  removed.ExpiresAt,
					LastSeenAt: removed.LastSeenAt,
					SuspectAt:  removed.SuspectAt,
					ReleasedAt: now,
					TTLSeconds: removed.TTLSeconds,
					HoldMillis: hold,
				},
				Fence: fences,
			}
			return append(rows, c.addTransition(st, from, row)), nil
		}
		lease.Resources = keep
		row := Transition{
			TS:        now,
			Op:        "shrink",
			Mode:      modeLabel(*lease),
			LeaseID:   lease.ID,
			Resources: drop,
			Remaining: resourceNames(keep),
			Holder:    &lease.Holder,
			Purpose:   lease.Purpose,
			Labels:    lease.Labels,
			Timing: Timing{
				RenewedAt:  lease.RenewedAt,
				ExpiresAt:  lease.ExpiresAt,
				LastSeenAt: lease.LastSeenAt,
				SuspectAt:  lease.SuspectAt,
				ReleasedAt: now,
				TTLSeconds: lease.TTLSeconds,
			},
			Fence: fences,
		}
		return append(rows, c.addTransition(st, from, row)), nil
	})
	if err != nil {
		return ShrinkResult{}, err
	}
	result := ShrinkResult{StateVersion: outcome.Version}
	if lease := outcome.State.lease(req.LeaseID); lease != nil {
		copied := *lease
		result.Lease = &copied
	} else {
		result.Released = true
	}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	return result, nil
}

// Expand adds resources to a lease that the token proves the caller holds. The
// existing grants and fences are untouched and the expiry is unchanged; only the
// named resources that are not already held are added. The operation is
// all-or-nothing: if any added resource is unavailable, nothing is added.
func (c *Client) Expand(ctx context.Context, req ExpandRequest) (ExpandResult, error) {
	if strings.TrimSpace(req.LeaseID) == "" || req.Token == "" {
		return ExpandResult{}, fmt.Errorf("%w: lease id and token are required", ErrInvalidRequest)
	}
	add, err := NormalizeResources(req.Resources)
	if err != nil {
		return ExpandResult{}, err
	}
	var added []string
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		lease := st.lease(req.LeaseID)
		if lease == nil {
			return nil, ErrLeaseNotFound
		}
		if !tokenMatches(lease.TokenHash, req.Token) {
			return nil, ErrTokenMismatch
		}
		leaseHolder := lease.Holder
		rows := c.pruneClaims(st, from, now, leaseHolder)
		rows = append(rows, c.observeLocks(st, from, now)...)
		lease = st.lease(req.LeaseID)
		if lease == nil || (leaseMode(*lease) != ModeLock && !lease.ExpiresAt.After(now)) {
			return rows, ErrLeaseExpired
		}
		held := make(map[string]bool, len(lease.Resources))
		for _, grant := range lease.Resources {
			held[grant.Resource] = true
		}
		missing := make([]string, 0, len(add))
		for _, resource := range add {
			if !held[resource] {
				missing = append(missing, resource)
			}
		}
		added = missing
		if len(missing) == 0 {
			// Every requested resource is already held: a no-op, with no history
			// row to replay as a change (unless lazy cleanup produced rows).
			return rows, nil
		}
		if blocking := overlappingWaitTicketViews(st, missing, now); len(blocking) > 0 {
			return rows, &QueueRequiredError{Waiters: blocking}
		}
		if leaseMode(*lease) == ModeLock {
			for _, resource := range missing {
				if st.Policy.capacity(resource) != 1 {
					return rows, fmt.Errorf("%w: lock resource %q has capacity %d; a lock is exclusive",
						ErrInvalidRequest, resource, st.Policy.capacity(resource))
				}
			}
		}
		if blockers := blockersForExcept(st, missing, lease.ID, now); len(blockers) > 0 {
			return rows, &DeniedError{Blockers: blockers}
		}
		if st.Fences == nil {
			st.Fences = Fences{}
		}
		fences := make(Fences, len(missing))
		for _, resource := range missing {
			st.Fences[resource]++
			fences[resource] = st.Fences[resource]
			lease.Resources = append(lease.Resources, ResourceGrant{
				Resource: resource, GrantedAt: now, Fence: st.Fences[resource],
			})
		}
		sort.Slice(lease.Resources, func(i, j int) bool {
			return lease.Resources[i].Resource < lease.Resources[j].Resource
		})
		row := Transition{
			TS:        now,
			Op:        "expand",
			Mode:      modeLabel(*lease),
			LeaseID:   lease.ID,
			Resources: missing,
			Remaining: resourceNames(lease.Resources),
			Holder:    &lease.Holder,
			Purpose:   lease.Purpose,
			Labels:    lease.Labels,
			Timing: Timing{
				AcquiredAt: lease.AcquiredAt,
				RenewedAt:  lease.RenewedAt,
				ExpiresAt:  lease.ExpiresAt,
				LastSeenAt: lease.LastSeenAt,
				SuspectAt:  lease.SuspectAt,
				TTLSeconds: lease.TTLSeconds,
			},
			Fence: fences,
		}
		return append(rows, c.addTransition(st, from, row)), nil
	})
	if err != nil {
		return ExpandResult{}, err
	}
	result := ExpandResult{StateVersion: outcome.Version, Added: added}
	if lease := outcome.State.lease(req.LeaseID); lease != nil {
		result.Lease = *lease
	}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	return result, nil
}

// Verify reports whether a lease currently holds the requested resources. A
// negative result is returned with Verified false and no error.
func (c *Client) Verify(ctx context.Context, req VerifyRequest) (VerifyResult, error) {
	if err := ctx.Err(); err != nil {
		return VerifyResult{}, err
	}
	if strings.TrimSpace(req.LeaseID) == "" {
		return VerifyResult{}, fmt.Errorf("%w: lease id is required", ErrInvalidRequest)
	}
	var resources []string
	if len(req.Resources) > 0 {
		var err error
		resources, err = NormalizeResources(req.Resources)
		if err != nil {
			return VerifyResult{}, err
		}
	}
	st, _, err := c.load()
	if err != nil {
		return VerifyResult{}, err
	}
	now := c.now()
	result := VerifyResult{LeaseID: req.LeaseID, CheckedAt: now, StateSeq: st.Seq}
	lease := st.lease(req.LeaseID)
	if lease == nil {
		result.Reason = "lease not found"
		return result, nil
	}
	view := leaseView(*lease, now)
	result.Lease = &view
	result.Suspect = view.Suspect
	if view.Expired {
		result.Reason = "lease expired"
		return result, nil
	}
	for _, resource := range resources {
		if !hasResource(lease.Resources, resource) {
			result.Reason = fmt.Sprintf("lease does not hold resource %q", resource)
			return result, nil
		}
	}
	result.Verified = true
	return result, nil
}

// Status returns the current document, optionally filtered.
func (c *Client) Status(ctx context.Context, req StatusRequest) (Status, error) {
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	st, _, err := c.load()
	if err != nil {
		return Status{}, err
	}
	now := c.now()
	var resources map[string]bool
	var resourceFilter []string
	if len(req.Resources) > 0 {
		normalized, err := NormalizeResources(req.Resources)
		if err != nil {
			return Status{}, err
		}
		resourceFilter = normalized
		resources = make(map[string]bool, len(normalized))
		for _, resource := range normalized {
			resources[resource] = true
		}
	}
	views := make([]LeaseView, 0, len(st.Leases))
	for _, lease := range st.Leases {
		if req.TicketID != "" {
			continue
		}
		if req.LeaseID != "" && lease.ID != req.LeaseID {
			continue
		}
		if resources != nil {
			match := false
			for _, grant := range lease.Resources {
				if resources[grant.Resource] {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		views = append(views, leaseView(lease, now))
	}
	sort.Slice(views, func(i, j int) bool {
		if !views[i].AcquiredAt.Equal(views[j].AcquiredAt) {
			return views[i].AcquiredAt.Before(views[j].AcquiredAt)
		}
		return views[i].ID < views[j].ID
	})
	// An id is a bearer capability: hand it out at creation, to the holder's own
	// listings, or when the caller asked for one by id — never to a listing anyone
	// can read.
	if req.LeaseID == "" && !req.IncludeIDs {
		for index := range views {
			if req.Holder.matches(views[index].Holder) {
				continue
			}
			views[index].ID = ""
		}
	}
	waiters := make([]WaitTicketView, 0, len(st.Waiters))
	if req.LeaseID == "" {
		for index, ticket := range st.Waiters {
			if req.TicketID != "" && ticket.ID != req.TicketID {
				continue
			}
			if resourceFilter != nil && !resourcesOverlap(ticket.Resources, resourceFilter) {
				continue
			}
			view := waitTicketView(ticket, index+1, now)
			if req.TicketID == "" && !req.IncludeIDs && !req.Holder.matches(ticket.Holder) {
				view.ID = ""
			}
			waiters = append(waiters, view)
		}
	}
	status := Status{
		Format:    st.Format,
		Seq:       st.Seq,
		WriteID:   st.WriteID,
		WrittenAt: st.WrittenAt,
		Policy:    st.Policy,
		History:   st.History,
		Leases:    views,
		Waiters:   waiters,
	}
	if req.IncludeRecent {
		status.Recent = st.Recent
	}
	return status, nil
}

// Get returns the whole lease node for one id: resources with their fences,
// holder, labels, purpose and timings, with the token hash omitted. The caller
// must already know the id; Get never enumerates.
func (c *Client) Get(ctx context.Context, leaseID string) (LeaseView, error) {
	if err := ctx.Err(); err != nil {
		return LeaseView{}, err
	}
	if strings.TrimSpace(leaseID) == "" {
		return LeaseView{}, fmt.Errorf("%w: get needs a lease id", ErrInvalidRequest)
	}
	st, _, err := c.load()
	if err != nil {
		return LeaseView{}, err
	}
	for _, lease := range st.Leases {
		if lease.ID == leaseID {
			return leaseView(lease, c.now()), nil
		}
	}
	return LeaseView{}, fmt.Errorf("%w: %s", ErrLeaseNotFound, leaseID)
}

// History returns transitions in the requested day range, merged with the
// live document's recent window.
func (c *Client) History(ctx context.Context, req HistoryRequest) ([]Transition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, _, err := c.load()
	if err != nil {
		return nil, err
	}
	today := utcDay(c.now())
	from, to := today, today
	switch {
	case !req.Day.IsZero():
		from, to = utcDay(req.Day), utcDay(req.Day)
	case !req.Since.IsZero() || !req.Until.IsZero():
		if !req.Since.IsZero() {
			from = utcDay(req.Since)
		}
		if !req.Until.IsZero() {
			to = utcDay(req.Until)
		} else {
			to = today
		}
		if req.Since.IsZero() {
			from = to
		}
	}
	if to.Before(from) {
		return nil, fmt.Errorf("%w: history range ends before it starts", ErrInvalidRequest)
	}
	rows, _, findings, err := c.readHistoryRange(from, to)
	if err != nil {
		return nil, err
	}
	var recent []Transition
	for _, row := range st.Recent {
		day := utcDay(row.TS)
		if !day.Before(from) && !day.After(to) {
			recent = append(recent, row)
		}
	}
	merged := mergeTransitions(rows, recent)
	var resources map[string]bool
	if len(req.Resources) > 0 {
		normalized, err := NormalizeResources(req.Resources)
		if err != nil {
			return nil, err
		}
		resources = make(map[string]bool, len(normalized))
		for _, resource := range normalized {
			resources[resource] = true
		}
	}
	filtered := make([]Transition, 0, len(merged))
	for _, row := range merged {
		if resources != nil {
			match := false
			for resource := range resources {
				if transitionHolds(row, resource) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		if req.LeaseID != "" && row.LeaseID != req.LeaseID {
			continue
		}
		if req.TicketID != "" && row.TicketID != req.TicketID {
			continue
		}
		if req.Subject != "" {
			matched := false
			if row.Holder != nil && row.Holder.Subject == req.Subject {
				matched = true
			}
			if row.By != nil && row.By.Subject == req.Subject {
				matched = true
			}
			if !matched {
				continue
			}
		}
		filtered = append(filtered, row)
	}
	if req.Limit > 0 && len(filtered) > req.Limit {
		filtered = filtered[len(filtered)-req.Limit:]
	}
	if len(findings) > 0 {
		return filtered, fmt.Errorf("%w: %s", ErrHistory, strings.Join(findings, "; "))
	}
	return filtered, nil
}

// Explain returns one lease's current view and every retained transition that
// names it.
func (c *Client) Explain(ctx context.Context, leaseID string) (Explanation, error) {
	if err := ctx.Err(); err != nil {
		return Explanation{}, err
	}
	if strings.TrimSpace(leaseID) == "" {
		return Explanation{}, fmt.Errorf("%w: lease id is required", ErrInvalidRequest)
	}
	st, _, err := c.load()
	if err != nil {
		return Explanation{}, err
	}
	now := c.now()
	exp := Explanation{LeaseID: leaseID}
	if lease := st.lease(leaseID); lease != nil {
		view := leaseView(*lease, now)
		exp.Lease = &view
		if leaseMode(*lease) == ModeLock {
			exp.Reclaim = &ReclaimView{Allowed: true, Evidence: evidenceKinds()}
			if view.Suspect {
				exp.Reclaim.Reason = "lock is suspect; proof of the holder's death may break it"
			} else {
				exp.Reclaim.Evidence = []string{EvidenceProcessGone, EvidenceBootChanged}
				exp.Reclaim.Reason = "the holder is not suspect; a reclaim needs verified process-gone or boot-changed proof, and an operator may break it"
			}
		}
	}
	rows, _, findings, err := c.readAllHistory()
	if err != nil {
		return Explanation{}, err
	}
	matched := make([]Transition, 0)
	for _, row := range rows {
		if row.LeaseID == leaseID {
			matched = append(matched, row)
		}
	}
	for _, row := range st.Recent {
		if row.LeaseID == leaseID {
			matched = append(matched, row)
		}
	}
	exp.Transitions = mergeTransitions(matched, nil)
	if exp.Lease == nil && len(exp.Transitions) == 0 {
		return Explanation{}, ErrLeaseNotFound
	}
	if len(findings) > 0 {
		return exp, fmt.Errorf("%w: %s", ErrHistory, strings.Join(findings, "; "))
	}
	return exp, nil
}

// Doctor checks the live document against the daily history.
func (c *Client) Doctor(ctx context.Context, req DoctorOptions) (DoctorReport, error) {
	if err := ctx.Err(); err != nil {
		return DoctorReport{}, err
	}
	report := DoctorReport{}
	st, _, err := c.load()
	if err != nil {
		report.Findings = append(report.Findings, err.Error())
		return report, nil
	}
	now := c.now()
	report.StateSeq = st.Seq
	report.Leases = len(st.Leases)
	report.Waiters = len(st.Waiters)
	for _, ticket := range st.Waiters {
		if !ticket.ExpiresAt.After(now) {
			report.ExpiredWaiters++
		}
	}
	for _, lease := range st.Leases {
		if leaseMode(lease) == ModeLock {
			if leaseView(lease, now).Suspect {
				report.Suspect++
			}
			continue
		}
		if !lease.ExpiresAt.After(now) {
			report.Expired++
		}
	}
	rows, files, findings, histErr := c.readAllHistory()
	if histErr != nil {
		report.Findings = append(report.Findings, histErr.Error())
	}
	report.Findings = append(report.Findings, findings...)
	report.History = files
	seqs := make(map[uint64]bool, len(rows))
	for _, row := range rows {
		if seqs[row.Seq] {
			report.Findings = append(report.Findings, fmt.Sprintf("history repeats sequence %d", row.Seq))
			continue
		}
		seqs[row.Seq] = true
	}
	missing := make([]uint64, 0)
	for _, row := range st.Recent {
		if seqs[row.Seq] {
			continue
		}
		if req.Fix {
			if appendErr := c.appendHistoryRow(row); appendErr != nil {
				report.Findings = append(report.Findings, fmt.Sprintf("sequence %d: %v", row.Seq, appendErr))
				continue
			}
			seqs[row.Seq] = true
			report.Fixed++
			continue
		}
		missing = append(missing, row.Seq)
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
	report.Missing = missing
	ordered := make([]uint64, 0, len(seqs))
	for seq := range seqs {
		ordered = append(ordered, seq)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	for i := 1; i < len(ordered); i++ {
		if ordered[i] != ordered[i-1]+1 {
			report.Findings = append(report.Findings, fmt.Sprintf("history gap between sequence %d and %d", ordered[i-1], ordered[i]))
		}
	}
	if len(ordered) > 0 && ordered[len(ordered)-1] > st.Seq {
		report.Findings = append(report.Findings, fmt.Sprintf("history sequence %d is ahead of the state sequence %d", ordered[len(ordered)-1], st.Seq))
	}
	if len(ordered) > 0 && ordered[len(ordered)-1] < st.Seq && len(report.Missing) == 0 && report.Fixed == 0 {
		report.Findings = append(report.Findings, fmt.Sprintf("history ends at sequence %d before the state sequence %d", ordered[len(ordered)-1], st.Seq))
	}
	names, listErr := c.backend.List(leaseDir)
	if listErr != nil {
		report.Findings = append(report.Findings, listErr.Error())
	}
	for _, name := range names {
		if name == "@state" {
			continue
		}
		if _, ok := parseHistoryName(name); !ok {
			report.Findings = append(report.Findings, fmt.Sprintf("unexpected entry %q in %s", name, leaseDir))
		}
	}
	report.OK = len(report.Findings) == 0 && len(report.Missing) == 0
	return report, nil
}

func (c *Client) buildHolder(in HolderInput) (Holder, error) {
	p := c.process()
	if in.Process != nil {
		supplied := *in.Process
		current := c.process()
		if supplied.Host == "" {
			supplied.Host = current.Host
		}
		if supplied.PID == 0 {
			supplied.PID = current.PID
		}
		if supplied.UID == 0 {
			supplied.UID = current.UID
		}
		if supplied.GID == 0 {
			supplied.GID = current.GID
		}
		if supplied.BootID == "" {
			supplied.BootID = current.BootID
		}
		if supplied.StartTicks == 0 {
			supplied.StartTicks = current.StartTicks
		}
		if supplied.Executable == "" {
			supplied.Executable = current.Executable
		}
		p = supplied
	}
	labels, err := normalizeLabels(in.Labels)
	if err != nil {
		return Holder{}, err
	}
	holder := Holder{
		Producer: strings.TrimSpace(in.Producer),
		Subject:  strings.TrimSpace(in.Subject),
		Run:      strings.TrimSpace(in.Run),
		Instance: strings.TrimSpace(in.Instance),
		Labels:   labels,
		Process:  p,
	}
	if holder.Producer == "" {
		return Holder{}, fmt.Errorf("%w: producer is required", ErrInvalidRequest)
	}
	for field, value := range map[string]string{
		"producer": holder.Producer,
		"subject":  holder.Subject,
		"run":      holder.Run,
		"instance": holder.Instance,
	} {
		if err := validateText(field, value, MaxIdentityBytes); err != nil {
			return Holder{}, err
		}
	}
	if err := validProcess(p); err != nil {
		return Holder{}, err
	}
	return holder, nil
}

// observeLocks marks a lock suspect once its heartbeat window has passed and
// records the transition. A suspect lock keeps blocking: time never frees it.
func (c *Client) observeLocks(st *State, from string, now time.Time) []Transition {
	var rows []Transition
	for i := range st.Leases {
		lease := &st.Leases[i]
		if leaseMode(*lease) != ModeLock || lease.Status != "held" || lease.SuspectAt.After(now) {
			continue
		}
		lease.Status = "suspect"
		holder := lease.Holder
		row := Transition{
			TS:        now,
			Op:        "suspect",
			Mode:      ModeLock,
			LeaseID:   lease.ID,
			Resources: resourceNames(lease.Resources),
			Holder:    &holder,
			Purpose:   lease.Purpose,
			Labels:    lease.Labels,
			Timing: Timing{
				AcquiredAt: lease.AcquiredAt,
				LastSeenAt: lease.LastSeenAt,
				SuspectAt:  lease.SuspectAt,
			},
			Fence: fencesFor(lease.Resources),
			By:    &By{Producer: "kudu-observer", Process: c.process()},
		}
		rows = append(rows, c.addTransition(st, from, row))
	}
	return rows
}

func blockersFor(st *State, resources []string, now time.Time) []Blocker {
	return blockersForExcept(st, resources, "", now)
}

// blockersForExcept is blockersFor with one lease excluded from the count. An
// expansion must not be blocked by the lease it is expanding: that lease already
// holds some of the caller's resources, and it is not a competitor for the ones
// being added.
func blockersForExcept(st *State, resources []string, exceptLeaseID string, now time.Time) []Blocker {
	var blockers []Blocker
	seen := make(map[string]bool)
	for _, resource := range resources {
		active := 0
		for _, lease := range st.Leases {
			if lease.ID == exceptLeaseID || !leaseBlocks(lease, now) {
				continue
			}
			grant, ok := grantFor(lease, resource)
			if !ok {
				continue
			}
			active++
			if active >= st.Policy.capacity(resource) && !seen[lease.ID] {
				seen[lease.ID] = true
				blockers = append(blockers, Blocker{
					Resource:  resource,
					LeaseID:   lease.ID,
					Mode:      leaseMode(lease),
					Status:    lease.Status,
					Holder:    lease.Holder,
					ExpiresAt: lease.ExpiresAt,
					SuspectAt: lease.SuspectAt,
					Fence:     grant.Fence,
				})
			}
		}
	}
	return blockers
}

func grantFor(lease Lease, resource string) (ResourceGrant, bool) {
	for _, grant := range lease.Resources {
		if grant.Resource == resource {
			return grant, true
		}
	}
	return ResourceGrant{}, false
}

func fencesFor(grants []ResourceGrant) Fences {
	fences := make(Fences, len(grants))
	for _, grant := range grants {
		fences[grant.Resource] = grant.Fence
	}
	return fences
}

func leaseTTLSeconds(ttl time.Duration) (int, error) {
	if ttl <= 0 {
		return 0, fmt.Errorf("%w: ttl must be positive", ErrInvalidRequest)
	}
	seconds := int(ttl / time.Second)
	if ttl%time.Second != 0 {
		seconds++
	}
	return seconds, nil
}

func normalizeMode(mode string) (string, error) {
	switch strings.TrimSpace(mode) {
	case "", ModeLease:
		return ModeLease, nil
	case ModeLock:
		return ModeLock, nil
	default:
		return "", fmt.Errorf("%w: mode must be %q or %q", ErrInvalidRequest, ModeLease, ModeLock)
	}
}

func normalizeEvidence(evidence Evidence) (Evidence, error) {
	evidence.Kind = strings.TrimSpace(evidence.Kind)
	if !validEvidenceKind(evidence.Kind) {
		return Evidence{}, fmt.Errorf("%w: evidence kind %q is not one of %s",
			ErrInvalidRequest, evidence.Kind, strings.Join(evidenceKinds(), ", "))
	}
	if err := validateText("evidence detail", evidence.Detail, MaxEvidenceBytes); err != nil {
		return Evidence{}, err
	}
	return evidence, nil
}

func byFor(holder Holder, reason string) *By {
	return &By{Producer: holder.Producer, Subject: holder.Subject, Reason: reason, Process: holder.Process}
}

func elapsedMillis(end, start time.Time) int64 {
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}
