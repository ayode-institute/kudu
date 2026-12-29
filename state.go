// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func defaultPolicy() Policy {
	return Policy{
		DefaultCapacity: 1,
		MinTTLSeconds:   MinTTLSeconds,
		MaxTTLSeconds:   MaxTTLSeconds,
	}
}

func (p Policy) capacity(resource string) int {
	if p.Capacity != nil {
		if n, ok := p.Capacity[resource]; ok && n > 0 {
			return n
		}
	}
	if p.DefaultCapacity > 0 {
		return p.DefaultCapacity
	}
	return 1
}

func (p Policy) validate() error {
	if p.DefaultCapacity < 1 {
		return fmt.Errorf("%w: default capacity must be at least 1", ErrCorruptState)
	}
	if p.MinTTLSeconds < 1 {
		return fmt.Errorf("%w: minimum ttl must be positive", ErrCorruptState)
	}
	if p.MaxTTLSeconds < p.MinTTLSeconds {
		return fmt.Errorf("%w: maximum ttl is below minimum ttl", ErrCorruptState)
	}
	for resource, capacity := range p.Capacity {
		if resource == "" {
			return fmt.Errorf("%w: capacity names an empty resource", ErrCorruptState)
		}
		if capacity < 1 {
			return fmt.Errorf("%w: capacity for %q must be at least 1", ErrCorruptState, resource)
		}
	}
	return nil
}

func (p Policy) checkTTL(seconds int) error {
	if seconds < p.MinTTLSeconds || seconds > p.MaxTTLSeconds {
		return fmt.Errorf("%w: ttl must be between %ds and %ds", ErrInvalidRequest, p.MinTTLSeconds, p.MaxTTLSeconds)
	}
	return nil
}

// claimMode reads a claim mode. An empty mode is a lease written before modes
// existed and stays a lease.
func claimMode(mode string) string {
	if mode == "" {
		return ModeLease
	}
	return mode
}

// leaseMode reads a lease's mode. An empty mode is a lease written before modes
// existed and stays a lease.
func leaseMode(lease Lease) string {
	return claimMode(lease.Mode)
}

// modeLabel is the mode to record on a history row: empty for a lease, the
// lock label for a lock.
func modeLabel(lease Lease) string {
	if leaseMode(lease) == ModeLock {
		return ModeLock
	}
	return ""
}

// leaseBlocks reports whether a live lease blocks a resource. A lock blocks
// until it is released or broken, even after its holder has gone silent; a
// lease stops blocking at ExpiresAt.
func leaseBlocks(lease Lease, now time.Time) bool {
	if leaseMode(lease) == ModeLock {
		return true
	}
	return lease.ExpiresAt.After(now)
}

func suspectSeconds(window time.Duration) (int, error) {
	if window == 0 {
		window = DefaultSuspectAfter
	}
	if window < MinSuspectAfter || window > MaxSuspectAfter {
		return 0, fmt.Errorf("%w: suspect window must be between %s and %s", ErrInvalidRequest, MinSuspectAfter, MaxSuspectAfter)
	}
	seconds := int(window / time.Second)
	if window%time.Second != 0 {
		seconds++
	}
	return seconds, nil
}

func validEvidenceKind(kind string) bool {
	switch kind {
	case EvidenceProcessGone, EvidenceBootChanged, EvidenceHolderStopped, EvidenceOperator:
		return true
	}
	return false
}

func evidenceKinds() []string {
	return []string{EvidenceProcessGone, EvidenceBootChanged, EvidenceHolderStopped, EvidenceOperator}
}

func decodeState(data []byte) (*State, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: empty document", ErrCorruptState)
	}
	var st State
	if err := json.Unmarshal(trimmed, &st); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptState, err)
	}
	if st.Format != StateFormat && st.Format != legacyStateFormat {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedState, st.Format)
	}
	return &st, nil
}

func encodeState(st *State) ([]byte, error) {
	if st.Leases == nil {
		st.Leases = []Lease{}
	}
	if st.Waiters == nil {
		st.Waiters = []WaitTicket{}
	}
	if st.Recent == nil {
		st.Recent = []Transition{}
	}
	if st.Fences == nil {
		st.Fences = Fences{}
	}
	b, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (s *State) lease(id string) *Lease {
	for i := range s.Leases {
		if s.Leases[i].ID == id {
			return &s.Leases[i]
		}
	}
	return nil
}

func (s *State) removeLease(id string) *Lease {
	for i := range s.Leases {
		if s.Leases[i].ID == id {
			lease := s.Leases[i]
			s.Leases = append(s.Leases[:i], s.Leases[i+1:]...)
			return &lease
		}
	}
	return nil
}

func (s *State) waiter(id string) *WaitTicket {
	for i := range s.Waiters {
		if s.Waiters[i].ID == id {
			return &s.Waiters[i]
		}
	}
	return nil
}

func (s *State) waiterIndex(id string) int {
	for i := range s.Waiters {
		if s.Waiters[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *State) removeWaiter(id string) *WaitTicket {
	for i := range s.Waiters {
		if s.Waiters[i].ID == id {
			ticket := s.Waiters[i]
			s.Waiters = append(s.Waiters[:i], s.Waiters[i+1:]...)
			return &ticket
		}
	}
	return nil
}

func (c *Client) addTransition(s *State, fromVersion string, row Transition) Transition {
	s.Seq++
	row.Format = HistoryFormat
	row.Seq = s.Seq
	row.StateRef.Seq = s.Seq
	row.StateRef.WriteID = s.WriteID
	row.StateRef.FromVersion = fromVersion
	s.Recent = append(s.Recent, row)
	c.trimRecent(s)
	return row
}

func (c *Client) trimRecent(s *State) {
	limit := c.recentLimit
	if limit <= 0 {
		limit = DefaultRecentLimit
	}
	if len(s.Recent) <= limit {
		return
	}
	s.Recent = append([]Transition(nil), s.Recent[len(s.Recent)-limit:]...)
}

func validateState(st *State, now time.Time) error {
	if st.Format != StateFormat && st.Format != legacyStateFormat {
		return fmt.Errorf("%w: %q", ErrUnsupportedState, st.Format)
	}
	if st.Seq == 0 {
		return fmt.Errorf("%w: sequence must be positive", ErrCorruptState)
	}
	if strings.TrimSpace(st.WriteID) == "" {
		return fmt.Errorf("%w: write id is missing", ErrCorruptState)
	}
	if st.WrittenAt.IsZero() {
		return fmt.Errorf("%w: written time is missing", ErrCorruptState)
	}
	if strings.TrimSpace(st.Writer.Service) == "" || st.Writer.PID <= 0 {
		return fmt.Errorf("%w: writer identity is incomplete", ErrCorruptState)
	}
	if err := st.Policy.validate(); err != nil {
		return err
	}
	if st.History.RetentionDays < 0 {
		return fmt.Errorf("%w: retention days must not be negative", ErrCorruptState)
	}
	if st.History.OldestRetainedDay != "" {
		if _, err := time.Parse("20060102", st.History.OldestRetainedDay); err != nil {
			return fmt.Errorf("%w: oldest retained day %q", ErrCorruptState, st.History.OldestRetainedDay)
		}
	}
	for resource, fence := range st.Fences {
		if resource == "" || fence == 0 {
			return fmt.Errorf("%w: invalid fence entry", ErrCorruptState)
		}
	}
	ids := make(map[string]bool, len(st.Leases))
	active := make(map[string]int, len(st.Leases))
	for i := range st.Leases {
		lease := &st.Leases[i]
		if lease.ID == "" || ids[lease.ID] {
			return fmt.Errorf("%w: duplicate or empty lease id %q", ErrCorruptState, lease.ID)
		}
		ids[lease.ID] = true
		if lease.Status != "held" && !(leaseMode(*lease) == ModeLock && lease.Status == "suspect") {
			return fmt.Errorf("%w: lease %s has status %q", ErrCorruptState, lease.ID, lease.Status)
		}
		switch leaseMode(*lease) {
		case ModeLease:
			if lease.TTLSeconds <= 0 || !lease.ExpiresAt.After(lease.AcquiredAt) {
				return fmt.Errorf("%w: lease %s has an invalid lifetime", ErrCorruptState, lease.ID)
			}
		case ModeLock:
			if lease.SuspectAfterSeconds <= 0 || lease.SuspectAt.IsZero() || lease.LastSeenAt.IsZero() {
				return fmt.Errorf("%w: lock %s has an incomplete suspect window", ErrCorruptState, lease.ID)
			}
			if !lease.ExpiresAt.IsZero() || lease.TTLSeconds != 0 {
				return fmt.Errorf("%w: lock %s carries lease timing", ErrCorruptState, lease.ID)
			}
		default:
			return fmt.Errorf("%w: lease %s has mode %q", ErrCorruptState, lease.ID, lease.Mode)
		}
		if !validTokenHash(lease.TokenHash) {
			return fmt.Errorf("%w: lease %s has an invalid token hash", ErrCorruptState, lease.ID)
		}
		if strings.TrimSpace(lease.Holder.Producer) == "" {
			return fmt.Errorf("%w: lease %s has no producer", ErrCorruptState, lease.ID)
		}
		for field, value := range map[string]string{
			"producer": lease.Holder.Producer,
			"subject":  lease.Holder.Subject,
			"run":      lease.Holder.Run,
			"instance": lease.Holder.Instance,
		} {
			if err := validateText(field, value, MaxIdentityBytes); err != nil {
				return err
			}
		}
		if err := validateLabels(lease.Holder.Labels); err != nil {
			return err
		}
		if err := validProcess(lease.Holder.Process); err != nil {
			return fmt.Errorf("%w: lease %s: %v", ErrCorruptState, lease.ID, err)
		}
		if err := validateText("purpose", lease.Purpose, MaxPurposeBytes); err != nil {
			return err
		}
		if err := validateLabels(lease.Labels); err != nil {
			return err
		}
		if lease.RequestedAt.IsZero() || lease.AcquiredAt.IsZero() || lease.RenewedAt.IsZero() {
			return fmt.Errorf("%w: lease %s has incomplete timing", ErrCorruptState, lease.ID)
		}
		names := resourceNames(lease.Resources)
		normalized, err := NormalizeResources(names)
		if err != nil {
			return fmt.Errorf("%w: lease %s: %v", ErrCorruptState, lease.ID, err)
		}
		if !sameStrings(names, normalized) {
			return fmt.Errorf("%w: lease %s resources are not canonical", ErrCorruptState, lease.ID)
		}
		seen := make(map[string]bool, len(lease.Resources))
		for _, grant := range lease.Resources {
			if seen[grant.Resource] {
				return fmt.Errorf("%w: lease %s repeats resource %q", ErrCorruptState, lease.ID, grant.Resource)
			}
			seen[grant.Resource] = true
			if grant.GrantedAt.IsZero() || grant.Fence == 0 {
				return fmt.Errorf("%w: lease %s has an incomplete grant", ErrCorruptState, lease.ID)
			}
			if st.Fences[grant.Resource] < grant.Fence {
				return fmt.Errorf("%w: lease %s has a fence ahead of the counter", ErrCorruptState, lease.ID)
			}
			if leaseBlocks(*lease, now) {
				active[grant.Resource]++
			}
			if leaseMode(*lease) == ModeLock && st.Policy.capacity(grant.Resource) != 1 {
				return fmt.Errorf("%w: lock %s holds %q, whose capacity is %d",
					ErrCorruptState, lease.ID, grant.Resource, st.Policy.capacity(grant.Resource))
			}
		}
	}
	for resource, count := range active {
		if count > st.Policy.capacity(resource) {
			return fmt.Errorf("%w: resource %q has %d holders for capacity %d",
				ErrCorruptState, resource, count, st.Policy.capacity(resource))
		}
	}
	var previousOrder uint64
	for i := range st.Waiters {
		ticket := &st.Waiters[i]
		if ticket.ID == "" || ids[ticket.ID] {
			return fmt.Errorf("%w: duplicate or empty ticket id %q", ErrCorruptState, ticket.ID)
		}
		ids[ticket.ID] = true
		if ticket.Order == 0 || ticket.Order <= previousOrder {
			return fmt.Errorf("%w: ticket %s order is not increasing", ErrCorruptState, ticket.ID)
		}
		if ticket.Order > st.Seq {
			return fmt.Errorf("%w: ticket %s order is ahead of the state sequence", ErrCorruptState, ticket.ID)
		}
		previousOrder = ticket.Order
		if !validTokenHash(ticket.TokenHash) {
			return fmt.Errorf("%w: ticket %s has an invalid token hash", ErrCorruptState, ticket.ID)
		}
		normalized, err := NormalizeResources(ticket.Resources)
		if err != nil {
			return fmt.Errorf("%w: ticket %s: %v", ErrCorruptState, ticket.ID, err)
		}
		if !sameStrings(ticket.Resources, normalized) {
			return fmt.Errorf("%w: ticket %s resources are not canonical", ErrCorruptState, ticket.ID)
		}
		switch claimMode(ticket.Mode) {
		case ModeLease:
			if ticket.LeaseTTLSeconds <= 0 || ticket.SuspectAfterSeconds != 0 {
				return fmt.Errorf("%w: ticket %s has invalid lease timing", ErrCorruptState, ticket.ID)
			}
		case ModeLock:
			if ticket.SuspectAfterSeconds <= 0 || ticket.LeaseTTLSeconds != 0 {
				return fmt.Errorf("%w: ticket %s has invalid lock timing", ErrCorruptState, ticket.ID)
			}
		default:
			return fmt.Errorf("%w: ticket %s has mode %q", ErrCorruptState, ticket.ID, ticket.Mode)
		}
		if strings.TrimSpace(ticket.Holder.Producer) == "" {
			return fmt.Errorf("%w: ticket %s has no producer", ErrCorruptState, ticket.ID)
		}
		for field, value := range map[string]string{
			"producer": ticket.Holder.Producer,
			"subject":  ticket.Holder.Subject,
			"run":      ticket.Holder.Run,
			"instance": ticket.Holder.Instance,
		} {
			if err := validateText(field, value, MaxIdentityBytes); err != nil {
				return err
			}
		}
		if err := validateLabels(ticket.Holder.Labels); err != nil {
			return err
		}
		if err := validProcess(ticket.Holder.Process); err != nil {
			return fmt.Errorf("%w: ticket %s: %v", ErrCorruptState, ticket.ID, err)
		}
		if err := validateText("purpose", ticket.Purpose, MaxPurposeBytes); err != nil {
			return err
		}
		if err := validateLabels(ticket.Labels); err != nil {
			return err
		}
		if err := validateText("idempotency key", ticket.IdempotencyKey, MaxIdentityBytes); err != nil {
			return err
		}
		if ticket.RequestedAt.IsZero() || ticket.EnqueuedAt.IsZero() || ticket.RenewedAt.IsZero() || ticket.WaitTTLSeconds <= 0 || !ticket.ExpiresAt.After(ticket.RenewedAt) {
			return fmt.Errorf("%w: ticket %s has incomplete timing", ErrCorruptState, ticket.ID)
		}
	}
	if len(st.Recent) == 0 {
		return fmt.Errorf("%w: transition window is empty", ErrCorruptState)
	}
	if len(st.Recent) > MaxRecentLimit {
		return fmt.Errorf("%w: transition window exceeds %d rows", ErrCorruptState, MaxRecentLimit)
	}
	var previous uint64
	for i, row := range st.Recent {
		if row.Format != HistoryFormat {
			return fmt.Errorf("%w: transition %d has format %q", ErrCorruptState, row.Seq, row.Format)
		}
		if row.Seq == 0 || row.Seq <= previous {
			return fmt.Errorf("%w: transition sequence is not increasing", ErrCorruptState)
		}
		if row.StateRef.Seq != row.Seq {
			return fmt.Errorf("%w: transition %d state sequence disagrees", ErrCorruptState, row.Seq)
		}
		if row.TS.IsZero() {
			return fmt.Errorf("%w: transition %d has no time", ErrCorruptState, row.Seq)
		}
		previous = row.Seq
		if i == len(st.Recent)-1 {
			if row.Seq != st.Seq {
				return fmt.Errorf("%w: last transition %d does not match state sequence %d", ErrCorruptState, row.Seq, st.Seq)
			}
			if row.StateRef.WriteID != st.WriteID {
				return fmt.Errorf("%w: last transition does not name the state write", ErrCorruptState)
			}
		}
	}
	return nil
}

func validTokenHash(hash string) bool {
	const prefix = "sha256:"
	if !strings.HasPrefix(hash, prefix) || len(hash) != len(prefix)+64 {
		return false
	}
	_, err := hex.DecodeString(hash[len(prefix):])
	return err == nil && strings.ToLower(hash[len(prefix):]) == hash[len(prefix):]
}

func validateText(field, text string, limit int) error {
	if len(text) > limit {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalidRequest, field, limit)
	}
	for _, r := range text {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			return fmt.Errorf("%w: %s contains a control character", ErrInvalidRequest, field)
		}
	}
	return nil
}

func validateLabels(labels map[string]string) error {
	if len(labels) == 0 {
		return nil
	}
	_, err := normalizeLabels(labels)
	return err
}

func leaseView(lease Lease, now time.Time) LeaseView {
	// The token hash never leaves the store, in any view.
	lease.TokenHash = ""
	if leaseMode(lease) == ModeLock {
		suspect := lease.Status == "suspect" || (!lease.SuspectAt.IsZero() && !lease.SuspectAt.After(now))
		if suspect && lease.Status == "held" {
			// The row is marked on the next mutation; the view is honest now.
			lease.Status = "suspect"
		}
		remaining := int64(0)
		if !suspect {
			remaining = int64(lease.SuspectAt.Sub(now) / time.Second)
		}
		return LeaseView{Lease: lease, Valid: true, Suspect: suspect, RemainingSeconds: remaining}
	}
	expired := !lease.ExpiresAt.After(now)
	remaining := int64(0)
	if !expired {
		remaining = int64(lease.ExpiresAt.Sub(now) / time.Second)
	}
	return LeaseView{Lease: lease, Valid: !expired, Expired: expired, RemainingSeconds: remaining}
}

func waitTicketView(ticket WaitTicket, position int, now time.Time) WaitTicketView {
	// The token hash never leaves the store, in any view.
	ticket.TokenHash = ""
	return WaitTicketView{
		WaitTicket: ticket,
		Position:   position,
		Expired:    !ticket.ExpiresAt.After(now),
	}
}
