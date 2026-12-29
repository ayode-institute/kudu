// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// EnqueueRequest asks to wait in FIFO order for a resource set. Its claim
// fields (Mode, TTL, SuspectAfter, Holder, Purpose, Labels) describe the lease
// or lock that a successful Claim will mint. WaitTTL bounds how long the ticket
// stays alive without RenewWait or CancelWait; zero selects DefaultTTLSeconds.
// IdempotencyKey, when set, reuses an active ticket with the same holder
// identity instead of creating a duplicate.
type EnqueueRequest struct {
	Resources      []string
	Mode           string
	TTL            time.Duration
	SuspectAfter   time.Duration
	Holder         HolderInput
	Purpose        string
	Labels         map[string]string
	RequestedAt    time.Time
	WaitTTL        time.Duration
	IdempotencyKey string
}

// EnqueueResult is a newly created or reused queued ticket. Token is shown
// only when the ticket was created; Kudu never stores it in clear text.
type EnqueueResult struct {
	Ticket       WaitTicketView `json:"ticket"`
	Token        string         `json:"token,omitempty"`
	Reused       bool           `json:"reused,omitempty"`
	StateVersion string         `json:"stateVersion"`
	HistoryError string         `json:"historyError,omitempty"`
}

// ClaimRequest asks to dequeue a ticket and mint a fresh lease from it. Only
// the holder of the ticket token may claim it.
type ClaimRequest struct {
	TicketID string
	Token    string
}

// ClaimResult reports either a granted lease or that the ticket is still
// waiting. Waiting is not an error: check Blockers, WaitersAhead, and the
// ticket's Position, renew the wait before its expiry, and claim again later.
type ClaimResult struct {
	Granted      bool            `json:"granted"`
	Lease        *Lease          `json:"lease,omitempty"`
	Token        string          `json:"token,omitempty"`
	Ticket       *WaitTicketView `json:"ticket,omitempty"`
	Blockers     []Blocker       `json:"blockers,omitempty"`
	WaitersAhead int             `json:"waitersAhead,omitempty"`
	StateVersion string          `json:"stateVersion"`
	HistoryError string          `json:"historyError,omitempty"`
}

// RenewWaitRequest extends a ticket's waiting lifetime. TTL zero keeps the
// current wait TTL. A queue wait uses one renewable liveness TTL; there is no
// separate non-extendable absolute deadline.
type RenewWaitRequest struct {
	TicketID string
	Token    string
	TTL      time.Duration
}

// RenewWaitResult is the renewed ticket without its token hash.
type RenewWaitResult struct {
	Ticket       WaitTicketView `json:"ticket"`
	StateVersion string         `json:"stateVersion"`
	HistoryError string         `json:"historyError,omitempty"`
}

// CancelWaitRequest removes a queued ticket explicitly.
type CancelWaitRequest struct {
	TicketID string
	Token    string
	Reason   string
}

// CancelWaitResult records the canceled ticket.
type CancelWaitResult struct {
	Ticket       WaitTicketView `json:"ticket"`
	CanceledAt   time.Time      `json:"canceledAt"`
	WaitedMillis int64          `json:"waitedMillis"`
	StateVersion string         `json:"stateVersion"`
	HistoryError string         `json:"historyError,omitempty"`
}

// waitTicketModeLabel mirrors modeLabel for a queued ticket: the lock label
// for a lock, empty for a lease.
func waitTicketModeLabel(ticket WaitTicket) string {
	if claimMode(ticket.Mode) == ModeLock {
		return ModeLock
	}
	return ""
}

// queueModeLabel mirrors modeLabel for a plain mode string.
func queueModeLabel(mode string) string {
	if claimMode(mode) == ModeLock {
		return ModeLock
	}
	return ""
}

func (c *Client) mintTicketID(st *State) string {
	for {
		candidate := fmt.Sprintf("tkt_%d_%s", st.Seq+1, hex.EncodeToString(c.randomBytes(16)))
		taken := false
		for _, ticket := range st.Waiters {
			if ticket.ID == candidate {
				taken = true
				break
			}
		}
		if !taken {
			return candidate
		}
	}
}

func sameHolderIdentity(a, b Holder) bool {
	return a.Producer == b.Producer &&
		a.Subject == b.Subject &&
		a.Run == b.Run &&
		a.Instance == b.Instance
}

func resourcesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, resource := range a {
		seen[resource] = true
	}
	for _, resource := range b {
		if seen[resource] {
			return true
		}
	}
	return false
}

// overlappingWaitTicketViews returns active queued tickets overlapping the
// requested resources, in FIFO order. Expired rows are ignored even before a
// mutating operation physically prunes them.
func overlappingWaitTicketViews(st *State, resources []string, now time.Time) []WaitTicketView {
	var out []WaitTicketView
	for i, ticket := range st.Waiters {
		if !ticket.ExpiresAt.After(now) {
			continue
		}
		if !resourcesOverlap(ticket.Resources, resources) {
			continue
		}
		out = append(out, waitTicketView(ticket, i+1, now))
	}
	return out
}

// overlappingWaitersAhead counts earlier active tickets sharing any resource
// with the ticket at index.
func overlappingWaitersAhead(st *State, index int, resources []string, now time.Time) int {
	ahead := 0
	for i := 0; i < index; i++ {
		ticket := st.Waiters[i]
		if !ticket.ExpiresAt.After(now) {
			continue
		}
		if resourcesOverlap(ticket.Resources, resources) {
			ahead++
		}
	}
	return ahead
}

type processKey struct {
	Host       string
	PID        int
	BootID     string
	StartTicks uint64
}

// pruneClaims lazily removes expired leases and queued tickets, and every
// ModeLease claim or queued ticket owned by a same-host process proven dead
// (absent PID, reused PID by start-ticks mismatch, or changed boot ID). ModeLock
// rows keep their explicit Break/Reclaim semantics. All removals are recorded
// as transitions with the ticket/lease id and the reason; the caller performs
// this in the same compare-and-swap that evaluates blockers and queue heads.
func (c *Client) pruneClaims(st *State, from string, now time.Time, detector Holder) []Transition {
	self := c.process()
	deathCache := make(map[processKey]string)
	deathReason := func(process Process) string {
		key := processKey{Host: process.Host, PID: process.PID, BootID: process.BootID, StartTicks: process.StartTicks}
		if reason, ok := deathCache[key]; ok {
			return reason
		}
		reason := processDeathReason(process, self)
		deathCache[key] = reason
		return reason
	}
	var rows []Transition
	keptLeases := st.Leases[:0]
	for _, lease := range st.Leases {
		if leaseMode(lease) == ModeLock {
			// A lock is never freed by time or auto-reaped; its suspect
			// transition is observed separately and explicit evidence breaks it.
			keptLeases = append(keptLeases, lease)
			continue
		}
		reason := ""
		if !lease.ExpiresAt.After(now) {
			reason = ReasonExpired
		} else if dead := deathReason(lease.Holder.Process); dead != "" {
			reason = dead
		}
		if reason == "" {
			keptLeases = append(keptLeases, lease)
			continue
		}
		holder := lease.Holder
		row := Transition{
			TS:        now,
			Op:        "expire",
			LeaseID:   lease.ID,
			Resources: resourceNames(lease.Resources),
			Holder:    &holder,
			Purpose:   lease.Purpose,
			Labels:    lease.Labels,
			Timing: Timing{
				AcquiredAt: lease.AcquiredAt,
				RenewedAt:  lease.RenewedAt,
				ExpiresAt:  lease.ExpiresAt,
				ReleasedAt: now,
				TTLSeconds: lease.TTLSeconds,
				HoldMillis: elapsedMillis(now, lease.AcquiredAt),
			},
			Reason: reason,
			By: &By{
				Producer: detector.Producer,
				Subject:  detector.Subject,
				Reason:   reason,
				Process:  detector.Process,
			},
		}
		rows = append(rows, c.addTransition(st, from, row))
	}
	st.Leases = keptLeases
	keptWaiters := st.Waiters[:0]
	for _, ticket := range st.Waiters {
		reason := ""
		if !ticket.ExpiresAt.After(now) {
			reason = ReasonExpired
		} else if dead := deathReason(ticket.Holder.Process); dead != "" {
			reason = dead
		}
		if reason == "" {
			keptWaiters = append(keptWaiters, ticket)
			continue
		}
		holder := ticket.Holder
		row := Transition{
			TS:        now,
			Op:        "expire",
			Mode:      waitTicketModeLabel(ticket),
			TicketID:  ticket.ID,
			Resources: append([]string(nil), ticket.Resources...),
			Holder:    &holder,
			Purpose:   ticket.Purpose,
			Labels:    ticket.Labels,
			Timing: Timing{
				RequestedAt:  ticket.RequestedAt,
				RenewedAt:    ticket.RenewedAt,
				ExpiresAt:    ticket.ExpiresAt,
				ReleasedAt:   now,
				TTLSeconds:   ticket.WaitTTLSeconds,
				WaitedMillis: elapsedMillis(now, ticket.EnqueuedAt),
			},
			Reason: reason,
			By: &By{
				Producer: detector.Producer,
				Subject:  detector.Subject,
				Reason:   reason,
				Process:  detector.Process,
			},
		}
		rows = append(rows, c.addTransition(st, from, row))
	}
	st.Waiters = keptWaiters
	return rows
}

// Enqueue creates a FIFO ticket for a resource set. Multiple tickets remain in
// arrival order; an earlier ticket blocks later overlapping tickets and direct
// acquisitions for any shared resource.
func (c *Client) Enqueue(ctx context.Context, req EnqueueRequest) (EnqueueResult, error) {
	resources, err := NormalizeResources(req.Resources)
	if err != nil {
		return EnqueueResult{}, err
	}
	mode, err := normalizeMode(req.Mode)
	if err != nil {
		return EnqueueResult{}, err
	}
	if mode == ModeLease && req.SuspectAfter != 0 {
		return EnqueueResult{}, fmt.Errorf("%w: a suspect window is only valid in lock mode", ErrInvalidRequest)
	}
	if mode == ModeLock && req.TTL != 0 {
		return EnqueueResult{}, fmt.Errorf("%w: lock mode takes a suspect window, not a ttl", ErrInvalidRequest)
	}
	if req.TTL < 0 {
		return EnqueueResult{}, fmt.Errorf("%w: ttl must not be negative", ErrInvalidRequest)
	}
	if req.WaitTTL < 0 {
		return EnqueueResult{}, fmt.Errorf("%w: wait ttl must not be negative", ErrInvalidRequest)
	}
	holder, err := c.buildHolder(req.Holder)
	if err != nil {
		return EnqueueResult{}, err
	}
	if err := validateText("purpose", req.Purpose, MaxPurposeBytes); err != nil {
		return EnqueueResult{}, err
	}
	labels, err := normalizeLabels(req.Labels)
	if err != nil {
		return EnqueueResult{}, err
	}
	if labels == nil {
		labels = holder.Labels
	}
	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	if err := validateText("idempotency key", idempotencyKey, MaxIdentityBytes); err != nil {
		return EnqueueResult{}, err
	}
	leaseSeconds := 0
	suspect := 0
	if mode == ModeLock {
		suspect, err = suspectSeconds(req.SuspectAfter)
		if err != nil {
			return EnqueueResult{}, err
		}
	} else if req.TTL != 0 {
		leaseSeconds, err = leaseTTLSeconds(req.TTL)
		if err != nil {
			return EnqueueResult{}, err
		}
	}
	waitSeconds := DefaultTTLSeconds
	if req.WaitTTL != 0 {
		waitSeconds, err = leaseTTLSeconds(req.WaitTTL)
		if err != nil {
			return EnqueueResult{}, err
		}
	}
	rowMode := ""
	if mode == ModeLock {
		rowMode = ModeLock
	}
	var ticketID, token string
	reused := false
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		reused = false
		ticketID = ""
		token = ""
		rows := c.pruneClaims(st, from, now, holder)
		if idempotencyKey != "" {
			for i := range st.Waiters {
				existing := &st.Waiters[i]
				if existing.IdempotencyKey == idempotencyKey && sameHolderIdentity(existing.Holder, holder) {
					ticketID = existing.ID
					reused = true
					return rows, nil
				}
			}
		}
		if mode == ModeLock {
			for _, resource := range resources {
				if st.Policy.capacity(resource) != 1 {
					return rows, fmt.Errorf("%w: lock resource %q has capacity %d; a lock is exclusive",
						ErrInvalidRequest, resource, st.Policy.capacity(resource))
				}
			}
		} else {
			if leaseSeconds == 0 {
				leaseSeconds = DefaultTTLSeconds
			}
			if err := st.Policy.checkTTL(leaseSeconds); err != nil {
				return rows, err
			}
		}
		if err := st.Policy.checkTTL(waitSeconds); err != nil {
			return rows, err
		}
		requestedAt := req.RequestedAt
		if requestedAt.IsZero() {
			requestedAt = now
		} else {
			requestedAt = requestedAt.UTC()
		}
		order := st.Seq + 1
		token = c.newToken()
		ticket := WaitTicket{
			ID:                  c.mintTicketID(st),
			TokenHash:           hashToken(token),
			Order:               order,
			Resources:           append([]string(nil), resources...),
			Holder:              holder,
			Purpose:             req.Purpose,
			Labels:              labels,
			Mode:                rowMode,
			LeaseTTLSeconds:     leaseSeconds,
			SuspectAfterSeconds: suspect,
			RequestedAt:         requestedAt,
			EnqueuedAt:          now,
			RenewedAt:           now,
			ExpiresAt:           now.Add(time.Duration(waitSeconds) * time.Second),
			WaitTTLSeconds:      waitSeconds,
			IdempotencyKey:      idempotencyKey,
		}
		ticketID = ticket.ID
		st.Waiters = append(st.Waiters, ticket)
		row := Transition{
			TS:        now,
			Op:        "enqueue",
			Mode:      rowMode,
			TicketID:  ticket.ID,
			Resources: append([]string(nil), resources...),
			Holder:    &ticket.Holder,
			Purpose:   ticket.Purpose,
			Labels:    ticket.Labels,
			Timing: Timing{
				RequestedAt: requestedAt,
				RenewedAt:   ticket.RenewedAt,
				ExpiresAt:   ticket.ExpiresAt,
				TTLSeconds:  waitSeconds,
			},
		}
		rows = append(rows, c.addTransition(st, from, row))
		return rows, nil
	})
	if err != nil {
		return EnqueueResult{}, err
	}
	result := EnqueueResult{Token: token, Reused: reused, StateVersion: outcome.Version}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	position := outcome.State.waiterIndex(ticketID)
	if position < 0 {
		return EnqueueResult{}, ErrWaitNotFound
	}
	ticket := outcome.State.Waiters[position]
	result.Ticket = waitTicketView(ticket, position+1, c.now())
	return result, nil
}

// Claim tries to dequeue a queued ticket exactly when it is the FIFO head for
// its overlapping resources and every resource is free. A pending result is
// not an error; the ticket remains queued for a later claim, renewal or
// cancellation. A granted claim mints a fresh lease id, token and fences.
func (c *Client) Claim(ctx context.Context, req ClaimRequest) (ClaimResult, error) {
	if strings.TrimSpace(req.TicketID) == "" || req.Token == "" {
		return ClaimResult{}, fmt.Errorf("%w: ticket id and token are required", ErrInvalidRequest)
	}
	var grantedLease *Lease
	var grantedToken string
	var pending *ClaimResult
	var grantedID string
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		grantedLease = nil
		grantedToken = ""
		grantedID = ""
		pending = nil
		original := st.waiter(req.TicketID)
		if original == nil {
			return nil, ErrWaitNotFound
		}
		if !tokenMatches(original.TokenHash, req.Token) {
			return nil, ErrWaitTokenMismatch
		}
		ticketHolder := original.Holder
		rows := c.pruneClaims(st, from, now, ticketHolder)
		if st.waiter(req.TicketID) == nil {
			return rows, ErrWaitExpired
		}
		index := st.waiterIndex(req.TicketID)
		ticket := st.Waiters[index]
		resources := append([]string(nil), ticket.Resources...)
		if claimMode(ticket.Mode) == ModeLock {
			for _, resource := range resources {
				if st.Policy.capacity(resource) != 1 {
					return rows, fmt.Errorf("%w: lock resource %q has capacity %d; a lock is exclusive",
						ErrInvalidRequest, resource, st.Policy.capacity(resource))
				}
			}
		}
		ahead := overlappingWaitersAhead(st, index, resources, now)
		blockers := blockersFor(st, resources, now)
		if ahead > 0 || len(blockers) > 0 {
			view := waitTicketView(ticket, index+1, now)
			pending = &ClaimResult{
				Granted:      false,
				Ticket:       &view,
				Blockers:     blockers,
				WaitersAhead: ahead,
			}
			return rows, nil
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
		removed := st.removeWaiter(ticket.ID)
		if removed == nil {
			return rows, ErrWaitNotFound
		}
		rowMode := ""
		if claimMode(removed.Mode) == ModeLock {
			rowMode = ModeLock
		}
		lease := Lease{
			ID:           c.mintLeaseID(st),
			TokenHash:    hashToken(token),
			Resources:    grants,
			Status:       "held",
			Holder:       removed.Holder,
			Purpose:      removed.Purpose,
			Labels:       removed.Labels,
			RequestedAt:  removed.RequestedAt,
			AcquiredAt:   now,
			RenewedAt:    now,
			RenewalCount: 0,
			Mode:         rowMode,
		}
		timing := Timing{
			RequestedAt:  removed.RequestedAt,
			AcquiredAt:   now,
			WaitedMillis: elapsedMillis(now, removed.RequestedAt),
		}
		if claimMode(removed.Mode) == ModeLock {
			lease.SuspectAfterSeconds = removed.SuspectAfterSeconds
			lease.LastSeenAt = now
			lease.SuspectAt = now.Add(time.Duration(removed.SuspectAfterSeconds) * time.Second)
			timing.LastSeenAt = lease.LastSeenAt
			timing.SuspectAt = lease.SuspectAt
		} else {
			seconds := removed.LeaseTTLSeconds
			if seconds == 0 {
				seconds = DefaultTTLSeconds
			}
			if err := st.Policy.checkTTL(seconds); err != nil {
				return rows, err
			}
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
			TicketID:  removed.ID,
			Resources: resources,
			Holder:    &lease.Holder,
			Purpose:   lease.Purpose,
			Labels:    lease.Labels,
			Timing:    timing,
			Fence:     fences,
		}
		rows = append(rows, c.addTransition(st, from, row))
		leaseCopy := lease
		grantedLease = &leaseCopy
		grantedToken = token
		grantedID = lease.ID
		return rows, nil
	})
	if err != nil {
		return ClaimResult{}, err
	}
	result := ClaimResult{StateVersion: outcome.Version}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	if grantedLease != nil {
		result.Granted = true
		result.Token = grantedToken
		if lease := outcome.State.lease(grantedID); lease != nil {
			copied := *lease
			result.Lease = &copied
		} else {
			copied := *grantedLease
			result.Lease = &copied
		}
		return result, nil
	}
	if pending != nil {
		result.Ticket = pending.Ticket
		result.Blockers = pending.Blockers
		result.WaitersAhead = pending.WaitersAhead
	}
	return result, nil
}

// RenewWait extends the wait TTL of a ticket that the token proves the caller
// owns. It never extends past the policy maximum in one step, but the caller
// may renew again; waiting has no separate non-renewable deadline.
func (c *Client) RenewWait(ctx context.Context, req RenewWaitRequest) (RenewWaitResult, error) {
	if strings.TrimSpace(req.TicketID) == "" || req.Token == "" {
		return RenewWaitResult{}, fmt.Errorf("%w: ticket id and token are required", ErrInvalidRequest)
	}
	if req.TTL < 0 {
		return RenewWaitResult{}, fmt.Errorf("%w: ttl must not be negative", ErrInvalidRequest)
	}
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		ticket := st.waiter(req.TicketID)
		if ticket == nil {
			return nil, ErrWaitNotFound
		}
		if !tokenMatches(ticket.TokenHash, req.Token) {
			return nil, ErrWaitTokenMismatch
		}
		if !ticket.ExpiresAt.After(now) {
			return nil, ErrWaitExpired
		}
		seconds := ticket.WaitTTLSeconds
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
		ticket.RenewedAt = now
		ticket.WaitTTLSeconds = seconds
		ticket.ExpiresAt = now.Add(time.Duration(seconds) * time.Second)
		ticket.RenewalCount++
		row := Transition{
			TS:        now,
			Op:        "renew",
			Mode:      waitTicketModeLabel(*ticket),
			TicketID:  ticket.ID,
			Resources: append([]string(nil), ticket.Resources...),
			Holder:    &ticket.Holder,
			Purpose:   ticket.Purpose,
			Labels:    ticket.Labels,
			Timing: Timing{
				RequestedAt: ticket.RequestedAt,
				RenewedAt:   ticket.RenewedAt,
				ExpiresAt:   ticket.ExpiresAt,
				TTLSeconds:  seconds,
			},
		}
		return []Transition{c.addTransition(st, from, row)}, nil
	})
	if err != nil {
		return RenewWaitResult{}, err
	}
	result := RenewWaitResult{StateVersion: outcome.Version}
	if position := outcome.State.waiterIndex(req.TicketID); position >= 0 {
		result.Ticket = waitTicketView(outcome.State.Waiters[position], position+1, c.now())
	}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	return result, nil
}

// CancelWait removes a queued ticket that the token proves the caller owns.
func (c *Client) CancelWait(ctx context.Context, req CancelWaitRequest) (CancelWaitResult, error) {
	if strings.TrimSpace(req.TicketID) == "" || req.Token == "" {
		return CancelWaitResult{}, fmt.Errorf("%w: ticket id and token are required", ErrInvalidRequest)
	}
	reason := strings.TrimSpace(req.Reason)
	if err := validateText("reason", reason, MaxPurposeBytes); err != nil {
		return CancelWaitResult{}, err
	}
	if reason == "" {
		reason = ReasonCanceled
	}
	var canceled WaitTicket
	var canceledPos int
	var waited int64
	var canceledAt time.Time
	outcome, err := c.update(ctx, func(st *State, from string, now time.Time) ([]Transition, error) {
		canceled = WaitTicket{}
		canceledPos = 0
		waited = 0
		canceledAt = time.Time{}
		index := st.waiterIndex(req.TicketID)
		if index < 0 {
			return nil, ErrWaitNotFound
		}
		ticket := st.Waiters[index]
		if !tokenMatches(ticket.TokenHash, req.Token) {
			return nil, ErrWaitTokenMismatch
		}
		if !ticket.ExpiresAt.After(now) {
			return nil, ErrWaitExpired
		}
		removed := st.removeWaiter(req.TicketID)
		if removed == nil {
			return nil, ErrWaitNotFound
		}
		canceled = *removed
		canceledPos = index + 1
		canceledAt = now
		waited = elapsedMillis(now, removed.EnqueuedAt)
		row := Transition{
			TS:        now,
			Op:        "cancel",
			Mode:      waitTicketModeLabel(*removed),
			TicketID:  removed.ID,
			Resources: append([]string(nil), removed.Resources...),
			Holder:    &removed.Holder,
			Purpose:   removed.Purpose,
			Labels:    removed.Labels,
			Timing: Timing{
				RequestedAt:  removed.RequestedAt,
				RenewedAt:    removed.RenewedAt,
				ExpiresAt:    removed.ExpiresAt,
				ReleasedAt:   now,
				TTLSeconds:   removed.WaitTTLSeconds,
				WaitedMillis: waited,
			},
			Reason: reason,
			By: &By{
				Producer: removed.Holder.Producer,
				Subject:  removed.Holder.Subject,
				Reason:   reason,
				Process:  removed.Holder.Process,
			},
		}
		return []Transition{c.addTransition(st, from, row)}, nil
	})
	if err != nil {
		return CancelWaitResult{}, err
	}
	result := CancelWaitResult{
		Ticket:       waitTicketView(canceled, canceledPos, canceledAt),
		CanceledAt:   canceledAt,
		WaitedMillis: waited,
		StateVersion: outcome.Version,
	}
	if outcome.HistoryErr != nil {
		result.HistoryError = outcome.HistoryErr.Error()
	}
	return result, nil
}
