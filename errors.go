// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

var (
	// ErrNotFound reports a missing table or file.
	ErrNotFound = errors.New("kudu: not found")
	// ErrAlreadyInitialized reports an existing lease document.
	ErrAlreadyInitialized = errors.New("kudu: already initialized")
	// ErrIncompleteInit reports a lease directory without a live document.
	ErrIncompleteInit = errors.New("kudu: lease directory exists without a state document")
	// ErrInvalidResource reports an unusable resource name.
	ErrInvalidResource = errors.New("kudu: invalid resource")
	// ErrInvalidRequest reports an unusable request.
	ErrInvalidRequest = errors.New("kudu: invalid request")
	// ErrCorruptState reports a document that violates its own invariants.
	ErrCorruptState = errors.New("kudu: corrupt state")
	// ErrUnsupportedState reports an unknown document format.
	ErrUnsupportedState = errors.New("kudu: unsupported state format")
	// ErrContended reports exhausted compare-and-swap retries.
	ErrContended = errors.New("kudu: state contended; retry limit reached")
	// ErrLeaseNotFound reports an unknown lease identifier.
	ErrLeaseNotFound = errors.New("kudu: lease not found")
	// ErrLeaseExpired reports a lease that is no longer held.
	ErrLeaseExpired = errors.New("kudu: lease expired or no longer held")
	// ErrTokenMismatch reports a holder token that does not match the lease.
	ErrTokenMismatch = errors.New("kudu: holder token does not match")
	// ErrNotMounted reports a root that is not a mounted file store.
	ErrNotMounted = errors.New("kudu: root is not a mounted file store")
	// ErrHistory reports an unreadable or unwritable history destination.
	ErrHistory = errors.New("kudu: history error")
	// ErrDenied classifies a refused acquisition.
	ErrDenied = errors.New("kudu: resources are held")
	// ErrQueueRequired classifies a direct acquisition refused because an
	// overlapping queued ticket is ahead of it.
	ErrQueueRequired = errors.New("kudu: resources are queue-governed; enqueue to wait")
	// ErrWaitNotFound reports an unknown queue ticket identifier.
	ErrWaitNotFound = errors.New("kudu: queue ticket not found")
	// ErrWaitExpired reports a queue ticket that is no longer waiting.
	ErrWaitExpired = errors.New("kudu: queue ticket expired or no longer queued")
	// ErrWaitTokenMismatch reports a queue ticket token that does not match.
	ErrWaitTokenMismatch = errors.New("kudu: queue ticket token does not match")
	// ErrReclaim classifies a refused reclaim: the named lease is absent, is not
	// the blocker, or is not suspect.
	ErrReclaim = errors.New("kudu: reclaim refused")
	// ErrLockNotSuspect reports a held lock whose evidence Kudu could not verify,
	// so it may be reclaimed only after its window or broken by an operator.
	ErrLockNotSuspect = errors.New("kudu: lock is not suspect")
)

// Blocker names one lease that prevents an acquisition.
type Blocker struct {
	Resource  string    `json:"resource"`
	LeaseID   string    `json:"leaseId"`
	Mode      string    `json:"mode,omitempty"`
	Status    string    `json:"status,omitempty"`
	Holder    Holder    `json:"holder"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	SuspectAt time.Time `json:"suspectAt,omitzero"`
	Fence     uint64    `json:"fence"`
}

// DeniedError reports the leases that hold the requested resources.
type DeniedError struct {
	Blockers []Blocker
}

func (e *DeniedError) Error() string {
	if len(e.Blockers) == 0 {
		return ErrDenied.Error()
	}
	parts := make([]string, 0, len(e.Blockers))
	for _, b := range e.Blockers {
		who := b.Holder.Producer
		if who == "" {
			who = "unknown producer"
		}
		if b.Mode == ModeLock {
			when := "heartbeat due " + b.SuspectAt.UTC().Format(time.RFC3339)
			if b.Status == "suspect" {
				when = "suspect since " + b.SuspectAt.UTC().Format(time.RFC3339)
			}
			parts = append(parts, fmt.Sprintf("%s held by %s (lock %s, %s, fence %d)",
				b.Resource, who, b.LeaseID, when, b.Fence))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s held by %s (lease %s, expires %s, fence %d)",
			b.Resource, who, b.LeaseID, b.ExpiresAt.UTC().Format(time.RFC3339), b.Fence))
	}
	sort.Strings(parts)
	return ErrDenied.Error() + ": " + strings.Join(parts, "; ")
}

// Unwrap allows errors.Is(err, ErrDenied).
func (e *DeniedError) Unwrap() error { return ErrDenied }

// QueueRequiredError reports the queued tickets that make the requested
// resources queue-governed. A direct acquisition must wait behind them (or
// enqueue) rather than bypassing FIFO.
type QueueRequiredError struct {
	Waiters []WaitTicketView `json:"waiters,omitempty"`
}

func (e *QueueRequiredError) Error() string {
	if len(e.Waiters) == 0 {
		return ErrQueueRequired.Error()
	}
	parts := make([]string, 0, len(e.Waiters))
	for _, waiter := range e.Waiters {
		who := waiter.Holder.Producer
		if who == "" {
			who = "unknown producer"
		}
		parts = append(parts, fmt.Sprintf("%s queued by %s (ticket %s, expires %s)",
			strings.Join(waiter.Resources, ","), who, waiter.ID, waiter.ExpiresAt.UTC().Format(time.RFC3339)))
	}
	return ErrQueueRequired.Error() + ": " + strings.Join(parts, "; ")
}

// Unwrap allows errors.Is(err, ErrQueueRequired).
func (e *QueueRequiredError) Unwrap() error { return ErrQueueRequired }
