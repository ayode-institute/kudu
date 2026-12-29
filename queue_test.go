// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func enqueue(t *testing.T, client *Client, producer string, resources ...string) EnqueueResult {
	t.Helper()
	result, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: resources,
		TTL:       10 * time.Minute,
		WaitTTL:   10 * time.Minute,
		Holder:    HolderInput{Producer: producer, Subject: "job-42"},
		Purpose:   "test",
	})
	if err != nil {
		t.Fatalf("enqueue %s %v: %v", producer, resources, err)
	}
	return result
}

func claim(t *testing.T, client *Client, ticket WaitTicketView, token string) ClaimResult {
	t.Helper()
	result, err := client.Claim(context.Background(), ClaimRequest{TicketID: ticket.ID, Token: token})
	if err != nil {
		t.Fatalf("claim %s: %v", ticket.ID, err)
	}
	return result
}

func releaseLease(t *testing.T, client *Client, grant Grant) {
	t.Helper()
	if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token}); err != nil {
		t.Fatalf("release %s: %v", grant.Lease.ID, err)
	}
}

func TestQueueFIFOAndFreshLeaseClaim(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	holder := acquire(t, client, "holder", "alpha")
	oldFence := holder.Lease.Resources[0].Fence

	w1 := enqueue(t, client, "worker-1", "alpha")
	w2 := enqueue(t, client, "worker-2", "alpha")
	w3 := enqueue(t, client, "worker-3", "alpha")
	if w1.Ticket.Position != 1 || w2.Ticket.Position != 2 || w3.Ticket.Position != 3 {
		t.Fatalf("positions = %d,%d,%d", w1.Ticket.Position, w2.Ticket.Position, w3.Ticket.Position)
	}
	if w1.Token == "" || w2.Token == "" || w3.Token == "" {
		t.Fatal("enqueue did not return ticket tokens")
	}

	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "direct"},
	})
	var queueErr *QueueRequiredError
	if !errors.As(err, &queueErr) || !errors.Is(err, ErrQueueRequired) {
		t.Fatalf("direct acquire = %v, want QueueRequiredError", err)
	}
	if len(queueErr.Waiters) != 3 {
		t.Fatalf("queue blockers = %d, want 3", len(queueErr.Waiters))
	}

	*clock = clock.Add(time.Minute)
	// The holder still blocks, but an earlier ticket also blocks the later one.
	second := claim(t, client, w2.Ticket, w2.Token)
	if second.Granted || second.WaitersAhead != 1 || len(second.Blockers) == 0 {
		t.Fatalf("second claim = %+v, want pending behind w1 and holder", second)
	}
	first := claim(t, client, w1.Ticket, w1.Token)
	if first.Granted || first.WaitersAhead != 0 || len(first.Blockers) != 1 || first.Blockers[0].LeaseID != holder.Lease.ID {
		t.Fatalf("first claim = %+v, want pending behind holder only", first)
	}
	// A queued ticket never preempts a held lease.
	if verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: holder.Lease.ID, Resources: []string{"alpha"}}); err != nil || !verified.Verified {
		t.Fatalf("holder verify = %+v, %v", verified, err)
	}
	releaseLease(t, client, holder)

	// Still no bypass: w1 is ahead of w2 even though the holder left.
	second = claim(t, client, w2.Ticket, w2.Token)
	if second.Granted || second.WaitersAhead != 1 {
		t.Fatalf("second claim after holder release = %+v, want pending behind w1", second)
	}
	first = claim(t, client, w1.Ticket, w1.Token)
	if !first.Granted || first.Lease == nil || first.Token == "" {
		t.Fatalf("first grant = %+v", first)
	}
	if first.Lease.ID == holder.Lease.ID {
		t.Fatal("claim reused the old holder's lease id")
	}
	if first.Lease.RequestedAt.IsZero() || first.Lease.AcquiredAt.Before(first.Lease.RequestedAt) {
		t.Fatalf("lease timing = requested %v acquired %v", first.Lease.RequestedAt, first.Lease.AcquiredAt)
	}
	if fence := first.Lease.Resources[0].Fence; fence <= oldFence {
		t.Fatalf("claim fence = %d, want greater than %d", fence, oldFence)
	}
	grant1 := Grant{Lease: *first.Lease, Token: first.Token}
	status, err := client.Status(context.Background(), StatusRequest{IncludeIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != 2 {
		t.Fatalf("waiters after w1 claim = %d, want 2", len(status.Waiters))
	}

	second = claim(t, client, w2.Ticket, w2.Token)
	if second.Granted || len(second.Blockers) != 1 || second.Blockers[0].LeaseID != first.Lease.ID {
		t.Fatalf("second claim behind w1 lease = %+v", second)
	}
	releaseLease(t, client, grant1)
	second = claim(t, client, w2.Ticket, w2.Token)
	if !second.Granted {
		t.Fatalf("second grant = %+v", second)
	}
	releaseLease(t, client, Grant{Lease: *second.Lease, Token: second.Token})
	third := claim(t, client, w3.Ticket, w3.Token)
	if !third.Granted {
		t.Fatalf("third grant = %+v", third)
	}
	releaseLease(t, client, Grant{Lease: *third.Lease, Token: third.Token})

	// Once the queue drains, immediate acquisition is normal again.
	immediate := acquire(t, client, "immediate", "alpha")
	if immediate.Lease.ID == "" {
		t.Fatal("immediate acquire after queue drain produced no lease")
	}

	history, err := client.History(context.Background(), HistoryRequest{LeaseID: first.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	var claimRow *Transition
	for i := range history {
		if history[i].Op == "acquire" && history[i].LeaseID == first.Lease.ID {
			claimRow = &history[i]
		}
	}
	if claimRow == nil || claimRow.TicketID != w1.Ticket.ID {
		t.Fatalf("claim history row = %+v, want ticket %s", claimRow, w1.Ticket.ID)
	}
	if claimRow.Timing.WaitedMillis < int64(time.Minute/time.Millisecond) {
		t.Fatalf("claim waitedMillis = %d, want >= 60000", claimRow.Timing.WaitedMillis)
	}
}

func TestQueueDisjointResourcesAndOverlapChain(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	holder := acquire(t, client, "holder", "bravo")

	wa := enqueue(t, client, "alpha-worker", "alpha")
	wb := enqueue(t, client, "bravo-worker", "bravo")

	// A waiter on a disjoint resource does not block an immediate acquisition.
	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "direct-alpha"},
	})
	if !errors.Is(err, ErrQueueRequired) {
		t.Fatalf("direct acquire behind matching waiter = %v, want ErrQueueRequired", err)
	}
	charlie := acquire(t, client, "direct-charlie", "charlie")

	// Disjoint tickets proceed independently even when one is earlier.
	ca := claim(t, client, wa.Ticket, wa.Token)
	if !ca.Granted || ca.WaitersAhead != 0 {
		t.Fatalf("alpha claim = %+v, want granted despite bravo waiter", ca)
	}
	releaseLease(t, client, Grant{Lease: *ca.Lease, Token: ca.Token})
	cb := claim(t, client, wb.Ticket, wb.Token)
	if cb.Granted {
		t.Fatalf("bravo claim = %+v, want blocked by holder", cb)
	}
	releaseLease(t, client, holder)
	releaseLease(t, client, charlie)
	cb = claim(t, client, wb.Ticket, wb.Token)
	if !cb.Granted {
		t.Fatalf("bravo claim after holder release = %+v", cb)
	}
	releaseLease(t, client, Grant{Lease: *cb.Lease, Token: cb.Token})

	// An earlier overlapping waiter blocks a later multi-key ticket even when
	// one of its resources is free.
	w1 := enqueue(t, client, "chain-1", "delta")
	w2 := enqueue(t, client, "chain-2", "delta", "echo")
	w3 := enqueue(t, client, "chain-3", "echo")
	c1 := claim(t, client, w1.Ticket, w1.Token)
	if !c1.Granted {
		t.Fatalf("chain-1 claim = %+v", c1)
	}
	c2 := claim(t, client, w2.Ticket, w2.Token)
	if c2.Granted || len(c2.Blockers) != 1 || c2.Blockers[0].Resource != "delta" {
		t.Fatalf("chain-2 claim = %+v, want blocked by chain-1 lease", c2)
	}
	releaseLease(t, client, Grant{Lease: *c1.Lease, Token: c1.Token})
	// w2 shares echo with w3 and is ahead, so w3 waits even though echo is free.
	c3 := claim(t, client, w3.Ticket, w3.Token)
	if c3.Granted || c3.WaitersAhead != 1 {
		t.Fatalf("chain-3 claim = %+v, want blocked behind w2", c3)
	}
	if _, err := client.CancelWait(context.Background(), CancelWaitRequest{TicketID: w2.Ticket.ID, Token: w2.Token}); err != nil {
		t.Fatalf("cancel chain-2: %v", err)
	}
	c3 = claim(t, client, w3.Ticket, w3.Token)
	if !c3.Granted {
		t.Fatalf("chain-3 claim after w2 cancel = %+v", c3)
	}
}

func TestQueueMultiKeyGrantIsAtomic(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	holder := acquire(t, client, "holder", "bravo")
	waiter := enqueue(t, client, "multi", "alpha", "bravo")

	before, _, err := client.load()
	if err != nil {
		t.Fatal(err)
	}
	pending := claim(t, client, waiter.Ticket, waiter.Token)
	if pending.Granted || len(pending.Blockers) == 0 || pending.Blockers[0].Resource != "bravo" {
		t.Fatalf("multi claim while bravo held = %+v", pending)
	}
	after, _, err := client.load()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Leases) != 1 || after.waiter(waiter.Ticket.ID) == nil {
		t.Fatalf("pending multi-key claim changed state: leases=%d waiters=%d", len(after.Leases), len(after.Waiters))
	}
	if after.Fences["alpha"] != before.Fences["alpha"] {
		t.Fatalf("pending multi-key claim advanced alpha fence: %d -> %d", before.Fences["alpha"], after.Fences["alpha"])
	}
	releaseLease(t, client, holder)
	grant := claim(t, client, waiter.Ticket, waiter.Token)
	if !grant.Granted || grant.Lease == nil || len(grant.Lease.Resources) != 2 {
		t.Fatalf("multi-key grant = %+v", grant)
	}
	if grant.Lease.Resources[0].Resource != "alpha" || grant.Lease.Resources[1].Resource != "bravo" {
		t.Fatalf("multi-key resources = %+v", grant.Lease.Resources)
	}
	for _, resource := range []string{"alpha", "bravo"} {
		verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID, Resources: []string{resource}})
		if err != nil || !verified.Verified {
			t.Fatalf("verify %s = %+v, %v", resource, verified, err)
		}
	}
}

func TestQueueTicketOwnershipAndStatusRedaction(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	w1 := enqueue(t, client, "worker-1", "alpha")
	w2 := enqueue(t, client, "worker-2", "bravo")
	if w1.Ticket.TokenHash != "" || w2.Ticket.TokenHash != "" {
		t.Fatal("enqueue result carried a token hash")
	}
	st, _, err := client.load()
	if err != nil {
		t.Fatal(err)
	}
	for _, ticket := range st.Waiters {
		if !validTokenHash(ticket.TokenHash) {
			t.Fatalf("stored ticket %s has invalid token hash %q", ticket.ID, ticket.TokenHash)
		}
		if ticket.TokenHash == hashToken(w1.Token) && ticket.ID == w2.Ticket.ID {
			t.Fatal("two tickets reused a token")
		}
	}

	if _, err := client.Claim(context.Background(), ClaimRequest{TicketID: w1.Ticket.ID, Token: "wrong"}); !errors.Is(err, ErrWaitTokenMismatch) {
		t.Fatalf("claim wrong token = %v", err)
	}
	if _, err := client.RenewWait(context.Background(), RenewWaitRequest{TicketID: w1.Ticket.ID, Token: "wrong"}); !errors.Is(err, ErrWaitTokenMismatch) {
		t.Fatalf("renew wrong token = %v", err)
	}
	if _, err := client.CancelWait(context.Background(), CancelWaitRequest{TicketID: w1.Ticket.ID, Token: "wrong"}); !errors.Is(err, ErrWaitTokenMismatch) {
		t.Fatalf("cancel wrong token = %v", err)
	}
	if _, err := client.Claim(context.Background(), ClaimRequest{TicketID: "tkt_missing", Token: w1.Token}); !errors.Is(err, ErrWaitNotFound) {
		t.Fatalf("claim missing ticket = %v", err)
	}
	if _, err := client.CancelWait(context.Background(), CancelWaitRequest{TicketID: "tkt_missing", Token: w1.Token}); !errors.Is(err, ErrWaitNotFound) {
		t.Fatalf("cancel missing ticket = %v", err)
	}
	if _, err := client.RenewWait(context.Background(), RenewWaitRequest{TicketID: "tkt_missing", Token: w1.Token}); !errors.Is(err, ErrWaitNotFound) {
		t.Fatalf("renew missing ticket = %v", err)
	}

	status, err := client.Status(context.Background(), StatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != 2 {
		t.Fatalf("status waiters = %d, want 2", len(status.Waiters))
	}
	for _, view := range status.Waiters {
		if view.ID != "" {
			t.Fatalf("default status leaked ticket id %q", view.ID)
		}
		if view.TokenHash != "" {
			t.Fatal("status leaked a token hash")
		}
	}
	own, err := client.Status(context.Background(), StatusRequest{Holder: &HolderMatch{Producer: "worker-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(own.Waiters) != 2 {
		t.Fatalf("holder listing changed waiter filtering: %d", len(own.Waiters))
	}
	if own.Waiters[0].ID != w1.Ticket.ID || own.Waiters[1].ID != "" {
		t.Fatalf("holder listing ids = %q, %q", own.Waiters[0].ID, own.Waiters[1].ID)
	}
	all, err := client.Status(context.Background(), StatusRequest{IncludeIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range all.Waiters {
		if view.ID == "" || view.TokenHash != "" {
			t.Fatalf("operator waiter listing = %+v", view)
		}
	}
	byTicket, err := client.Status(context.Background(), StatusRequest{TicketID: w1.Ticket.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(byTicket.Leases) != 0 || len(byTicket.Waiters) != 1 || byTicket.Waiters[0].ID != w1.Ticket.ID || byTicket.Waiters[0].TokenHash != "" {
		t.Fatalf("by-ticket status = %+v", byTicket)
	}

	grant := claim(t, client, w1.Ticket, w1.Token)
	if !grant.Granted {
		t.Fatalf("valid claim = %+v", grant)
	}
	if _, err := client.Claim(context.Background(), ClaimRequest{TicketID: w1.Ticket.ID, Token: w1.Token}); !errors.Is(err, ErrWaitNotFound) {
		t.Fatalf("reclaim consumed ticket = %v, want ErrWaitNotFound", err)
	}
	if _, err := client.CancelWait(context.Background(), CancelWaitRequest{TicketID: w1.Ticket.ID, Token: w1.Token}); !errors.Is(err, ErrWaitNotFound) {
		t.Fatalf("cancel consumed ticket = %v, want ErrWaitNotFound", err)
	}
	if _, err := client.RenewWait(context.Background(), RenewWaitRequest{TicketID: w1.Ticket.ID, Token: w1.Token}); !errors.Is(err, ErrWaitNotFound) {
		t.Fatalf("renew consumed ticket = %v, want ErrWaitNotFound", err)
	}
}

func TestRenewWaitIsRenewableHeartbeat(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	start := *clock
	waiter := enqueue(t, client, "worker", "alpha")
	// Enqueue helper uses 10m; check the default separately below.
	if waiter.Ticket.EnqueuedAt != start || !waiter.Ticket.ExpiresAt.Equal(start.Add(10*time.Minute)) {
		t.Fatalf("ticket timing = %+v", waiter.Ticket)
	}

	// Renew past the original expiry: there is no absolute deadline.
	*clock = clock.Add(9 * time.Minute)
	renewed, err := client.RenewWait(context.Background(), RenewWaitRequest{TicketID: waiter.Ticket.ID, Token: waiter.Token, TTL: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Ticket.RenewalCount != 1 || !renewed.Ticket.ExpiresAt.Equal(clock.Add(2*time.Minute)) {
		t.Fatalf("renewed ticket = %+v", renewed.Ticket)
	}
	if renewed.Ticket.TokenHash != "" {
		t.Fatal("renew result carried a token hash")
	}
	*clock = clock.Add(90 * time.Second) // past the original 10m expiry, less than 2m after renew
	renewed, err = client.RenewWait(context.Background(), RenewWaitRequest{TicketID: waiter.Ticket.ID, Token: waiter.Token})
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Ticket.RenewalCount != 2 || renewed.Ticket.WaitTTLSeconds != 120 {
		t.Fatalf("zero-ttl renewal = %+v", renewed.Ticket)
	}
	grant := claim(t, client, waiter.Ticket, waiter.Token)
	if !grant.Granted {
		t.Fatalf("claim after renewals = %+v", grant)
	}
	releaseLease(t, client, Grant{Lease: *grant.Lease, Token: grant.Token})

	// A silent wait expires and is lazily removed by the next acquisition.
	expiring := enqueue(t, client, "expiring", "bravo")
	*clock = clock.Add(11 * time.Minute)
	_, err = client.RenewWait(context.Background(), RenewWaitRequest{TicketID: expiring.Ticket.ID, Token: expiring.Token})
	if !errors.Is(err, ErrWaitExpired) {
		t.Fatalf("renew expired ticket = %v, want ErrWaitExpired", err)
	}
	// The expired ticket is logically expired before any mutation.
	status, err := client.Status(context.Background(), StatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != 1 || !status.Waiters[0].Expired {
		t.Fatalf("expired waiter view = %+v", status.Waiters)
	}
	immediate := acquire(t, client, "after-expiry", "bravo")
	if immediate.Lease.ID == "" {
		t.Fatal("expired waiter still blocked acquisition")
	}
	history, err := client.History(context.Background(), HistoryRequest{TicketID: expiring.Ticket.ID})
	if err != nil {
		t.Fatal(err)
	}
	var expiredRow *Transition
	for i := range history {
		if history[i].Op == "expire" {
			expiredRow = &history[i]
		}
	}
	if expiredRow == nil || expiredRow.Reason != ReasonExpired || expiredRow.TicketID != expiring.Ticket.ID {
		t.Fatalf("expired waiter history = %+v", history)
	}

	// WaitTTL zero selects the default, and a below-minimum wait TTL is refused.
	defaulted, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"charlie"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "default-wait"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if defaulted.Ticket.WaitTTLSeconds != DefaultTTLSeconds {
		t.Fatalf("default wait ttl = %d, want %d", defaulted.Ticket.WaitTTLSeconds, DefaultTTLSeconds)
	}
	if _, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"delta"}, TTL: 10 * time.Minute, WaitTTL: time.Second,
		Holder: HolderInput{Producer: "too-short"},
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("too-short wait ttl = %v, want ErrInvalidRequest", err)
	}
}

func TestCancelWaitAdvancesAndRecordsReason(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	w1 := enqueue(t, client, "worker-1", "alpha")
	w2 := enqueue(t, client, "worker-2", "alpha")
	*clock = clock.Add(30 * time.Second)
	canceled, err := client.CancelWait(context.Background(), CancelWaitRequest{
		TicketID: w1.Ticket.ID, Token: w1.Token, Reason: "route changed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if canceled.WaitedMillis != int64(30*time.Second/time.Millisecond) || !canceled.CanceledAt.Equal(*clock) {
		t.Fatalf("cancel result = %+v", canceled)
	}
	if canceled.Ticket.TokenHash != "" {
		t.Fatal("cancel result carried a token hash")
	}
	status, err := client.Status(context.Background(), StatusRequest{IncludeIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != 1 || status.Waiters[0].ID != w2.Ticket.ID || status.Waiters[0].Position != 1 {
		t.Fatalf("waiters after cancel = %+v", status.Waiters)
	}
	if _, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "direct"},
	}); !errors.Is(err, ErrQueueRequired) {
		t.Fatalf("direct acquire behind remaining waiter = %v", err)
	}
	grant := claim(t, client, w2.Ticket, w2.Token)
	if !grant.Granted {
		t.Fatalf("next waiter claim = %+v", grant)
	}
	history, err := client.History(context.Background(), HistoryRequest{TicketID: w1.Ticket.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Op != "enqueue" || history[1].Op != "cancel" ||
		history[1].Reason != "route changed" || history[1].TicketID != w1.Ticket.ID {
		t.Fatalf("cancel history = %+v", history)
	}

	// An expired ticket cannot be canceled explicitly; lazy pruning removes it.
	expiring := enqueue(t, client, "worker-3", "bravo")
	*clock = clock.Add(11 * time.Minute)
	if _, err := client.CancelWait(context.Background(), CancelWaitRequest{TicketID: expiring.Ticket.ID, Token: expiring.Token}); !errors.Is(err, ErrWaitExpired) {
		t.Fatalf("cancel expired ticket = %v, want ErrWaitExpired", err)
	}
}

func TestBootChangePrunesLeasesAndWaitersButKeepsLocks(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	clock := &now
	fake := newFakeBackend()
	missingConfig := t.TempDir() + "/missing.json"
	oldProcess := testProcess()
	oldProcess.BootID = "boot-old"
	newProcess := testProcess()
	newProcess.BootID = "boot-new"
	oldClient := New(fake, Options{
		Now: func() time.Time { return *clock }, Process: oldProcess, ConfigPath: missingConfig,
		MaxRetries: 5, RetryDelay: time.Millisecond,
	})
	mustInit(t, oldClient)
	lease := acquire(t, oldClient, "dead-boot", "alpha")
	waiterBravo := enqueue(t, oldClient, "dead-boot", "bravo")
	waiterCharlie := enqueue(t, oldClient, "dead-boot", "charlie")
	lock, err := oldClient.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"delta"}, Mode: ModeLock, SuspectAfter: time.Minute,
		Holder: HolderInput{Producer: "dead-boot-lock"},
	})
	if err != nil {
		t.Fatal(err)
	}

	newClient := New(fake, Options{
		Now: func() time.Time { return *clock }, Process: newProcess, ConfigPath: missingConfig,
		MaxRetries: 5, RetryDelay: time.Millisecond,
	})
	// One acquisition after a boot change reaps the old process's lease and both
	// waiters in the same commit; the lock stays for explicit Break/Reclaim.
	if _, err := newClient.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"echo"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "new-boot"},
	}); err != nil {
		t.Fatal(err)
	}
	status, err := newClient.Status(context.Background(), StatusRequest{IncludeIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != 0 {
		t.Fatalf("waiters after boot change = %+v, want none", status.Waiters)
	}
	foundLease, foundLock := false, false
	for _, view := range status.Leases {
		if view.ID == lease.Lease.ID {
			foundLease = true
		}
		if view.ID == lock.Lease.ID {
			foundLock = true
		}
	}
	if foundLease || !foundLock {
		t.Fatalf("leases after boot change: old lease present=%v lock present=%v", foundLease, foundLock)
	}
	history, err := newClient.History(context.Background(), HistoryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	bootReaped := make(map[string]string)
	for _, row := range history {
		if row.Reason == EvidenceBootChanged {
			if row.LeaseID != "" {
				bootReaped[row.LeaseID] = row.Op
			}
			if row.TicketID != "" {
				bootReaped[row.TicketID] = row.Op
			}
		}
	}
	for _, id := range []string{lease.Lease.ID, waiterBravo.Ticket.ID, waiterCharlie.Ticket.ID} {
		if bootReaped[id] != "expire" {
			t.Fatalf("%s was not reaped with boot-changed expire row: %+v", id, bootReaped)
		}
	}
	if _, ok := bootReaped[lock.Lease.ID]; ok {
		t.Fatal("ModeLock was auto-reaped on boot change")
	}
}

func TestProcessGoneAndPIDReusePrunedLazily(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	missingPID := Process{Host: "alpha-host", PID: 1073741824, BootID: "boot-test", StartTicks: 1}
	gone, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "gone", Process: &missingPID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A later acquisition removes the absent-PID lease.
	live := acquire(t, client, "live", "bravo")
	if status, _ := client.Status(context.Background(), StatusRequest{LeaseID: gone.Lease.ID}); len(status.Leases) != 0 {
		t.Fatal("absent-PID lease survived an acquisition")
	}
	history, err := client.History(context.Background(), HistoryRequest{LeaseID: gone.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	var goneRow *Transition
	for i := range history {
		if history[i].Op == "expire" {
			goneRow = &history[i]
		}
	}
	if goneRow == nil || goneRow.Reason != EvidenceProcessGone || goneRow.LeaseID != gone.Lease.ID {
		t.Fatalf("process-gone lease history = %+v", history)
	}

	// A live PID with different start ticks is PID reuse: process-gone.
	actualTicks, err := startTicks("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	reusedPID := Process{Host: "alpha-host", PID: os.Getpid(), BootID: "boot-test", StartTicks: actualTicks + 1}
	reused, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"charlie"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "reused", Process: &reusedPID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"delta"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "live-2"},
	}); err != nil {
		t.Fatal(err)
	}
	if status, _ := client.Status(context.Background(), StatusRequest{LeaseID: reused.Lease.ID}); len(status.Leases) != 0 {
		t.Fatal("PID-reuse lease survived an acquisition")
	}
	reusedHistory, err := client.History(context.Background(), HistoryRequest{LeaseID: reused.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	foundReusedExpire := false
	for _, row := range reusedHistory {
		if row.Op == "expire" && row.Reason == EvidenceProcessGone {
			foundReusedExpire = true
		}
	}
	if !foundReusedExpire {
		t.Fatalf("PID-reuse lease history = %+v", reusedHistory)
	}

	// A queued ticket owned by a dead process is removed by the dequeue path.
	deadTicket, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"echo"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "dead-waiter", Process: &missingPID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Claim(context.Background(), ClaimRequest{TicketID: deadTicket.Ticket.ID, Token: deadTicket.Token}); !errors.Is(err, ErrWaitExpired) {
		t.Fatalf("claim dead-process ticket = %v, want ErrWaitExpired", err)
	}
	ticketHistory, err := client.History(context.Background(), HistoryRequest{TicketID: deadTicket.Ticket.ID})
	if err != nil {
		t.Fatal(err)
	}
	foundDeadTicket := false
	for _, row := range ticketHistory {
		if row.Op == "expire" && row.TicketID == deadTicket.Ticket.ID && row.Reason == EvidenceProcessGone {
			foundDeadTicket = true
		}
	}
	if !foundDeadTicket {
		t.Fatalf("dead-process ticket history = %+v", ticketHistory)
	}

	// Different-host entries cannot be verified and stay until their TTL.
	foreignPID := Process{Host: "other-host", PID: 1, BootID: "boot-test", StartTicks: 1}
	foreign, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"golf"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "foreign", Process: &foreignPID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"hotel"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "live-3"},
	}); err != nil {
		t.Fatal(err)
	}
	if view, err := client.Get(context.Background(), foreign.Lease.ID); err != nil || !view.Valid {
		t.Fatalf("foreign-host lease was reaped early: %+v, %v", view, err)
	}
	*clock = clock.Add(11 * time.Minute)
	acquire(t, client, "after-expiry", "golf")
	foreignHistory, err := client.History(context.Background(), HistoryRequest{LeaseID: foreign.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	foundForeignExpire := false
	for _, row := range foreignHistory {
		if row.Op == "expire" && row.Reason == ReasonExpired {
			foundForeignExpire = true
		}
	}
	if !foundForeignExpire {
		t.Fatalf("foreign-host lease history = %+v", foreignHistory)
	}
	if dead := processDeathReason(Process{Host: "alpha-host", BootID: "boot-test", PID: 1073741824}, testProcess()); dead != "" {
		t.Fatalf("legacy missing start ticks was guessed dead: %q", dead)
	}
	_ = live
}

func TestQueueStatusHistoryDoctorAndRecent(t *testing.T) {
	client, fake, clock := testClient(t)
	mustInit(t, client)
	w1 := enqueue(t, client, "worker-1", "alpha")
	*clock = clock.Add(30 * time.Second)
	if _, err := client.RenewWait(context.Background(), RenewWaitRequest{TicketID: w1.Ticket.ID, Token: w1.Token, TTL: 10 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	grant := claim(t, client, w1.Ticket, w1.Token)
	if !grant.Granted {
		t.Fatalf("claim = %+v", grant)
	}
	releaseLease(t, client, Grant{Lease: *grant.Lease, Token: grant.Token})

	w2 := enqueue(t, client, "worker-2", "bravo")
	*clock = clock.Add(11 * time.Minute) // expires w2
	acquire(t, client, "worker-3", "charlie")

	w3 := enqueue(t, client, "worker-3", "delta")
	*clock = clock.Add(11 * time.Minute)
	status, err := client.Status(context.Background(), StatusRequest{IncludeRecent: true, IncludeIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != 1 || !status.Waiters[0].Expired || status.Waiters[0].ID != w3.Ticket.ID {
		t.Fatalf("status waiters = %+v", status.Waiters)
	}
	seenOps := make(map[string]bool)
	for _, row := range status.Recent {
		seenOps[row.Op] = true
	}
	for _, op := range []string{"enqueue", "renew", "acquire", "release", "expire"} {
		if !seenOps[op] {
			t.Fatalf("recent window missing %q: %+v", op, status.Recent)
		}
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK || report.Waiters != 1 || report.ExpiredWaiters != 1 {
		t.Fatalf("doctor = %+v, want OK with 1 waiter (1 expired)", report)
	}
	// Doctor is read-only and does not prune.
	if statusAfter, _ := client.Status(context.Background(), StatusRequest{IncludeIDs: true}); len(statusAfter.Waiters) != 1 {
		t.Fatal("doctor pruned a waiter")
	}

	history1, err := client.History(context.Background(), HistoryRequest{TicketID: w1.Ticket.ID})
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	var claimLease string
	for _, row := range history1 {
		ops = append(ops, row.Op)
		if row.Op == "acquire" {
			claimLease = row.LeaseID
		}
	}
	if strings.Join(ops, ",") != "enqueue,renew,acquire" || claimLease != grant.Lease.ID {
		t.Fatalf("ticket history = %+v", history1)
	}
	history2, err := client.History(context.Background(), HistoryRequest{TicketID: w2.Ticket.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(history2) != 2 || history2[1].Op != "expire" || history2[1].Reason != ReasonExpired {
		t.Fatalf("expired ticket history = %+v", history2)
	}

	// Queue transitions ride the recent window for doctor --fix.
	fake.failAppend = errors.New("history unavailable")
	w4 := enqueue(t, client, "worker-4", "echo")
	if w4.HistoryError == "" {
		t.Fatal("failed queue history append was not reported")
	}
	fake.failAppend = nil
	missing, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing.Missing) == 0 {
		t.Fatal("doctor did not report the missing enqueue row")
	}
	fixed, err := client.Doctor(context.Background(), DoctorOptions{Fix: true})
	if err != nil {
		t.Fatal(err)
	}
	if fixed.Fixed == 0 || !fixed.OK {
		t.Fatalf("doctor fix = %+v", fixed)
	}
	repaired, err := client.History(context.Background(), HistoryRequest{TicketID: w4.Ticket.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(repaired) != 1 || repaired[0].Op != "enqueue" {
		t.Fatalf("repaired history = %+v", repaired)
	}
}

func TestQueueIdempotencyKeyAndLockMode(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	first, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "worker-1"}, IdempotencyKey: "job-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "worker-1"}, IdempotencyKey: "job-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Reused || second.Token != "" || second.Ticket.ID != first.Ticket.ID || second.Ticket.Position != 1 {
		t.Fatalf("idempotent enqueue = %+v, want reused ticket without a new token", second)
	}
	other, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"bravo"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "worker-2"}, IdempotencyKey: "job-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if other.Reused || other.Ticket.ID == first.Ticket.ID {
		t.Fatalf("same key for another holder = %+v", other)
	}
	status, err := client.Status(context.Background(), StatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != 2 {
		t.Fatalf("idempotent enqueue created duplicates: %d", len(status.Waiters))
	}
	grant := claim(t, client, first.Ticket, first.Token)
	if !grant.Granted {
		t.Fatalf("claim first with original token = %+v", grant)
	}
	// Once the ticket is consumed, the same key starts a fresh ticket.
	third, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "worker-1"}, IdempotencyKey: "job-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if third.Reused || third.Ticket.ID == first.Ticket.ID || third.Token == "" {
		t.Fatalf("re-enqueue after consumption = %+v", third)
	}

	// Lock-mode tickets preserve their mode and suspect window through claim.
	lockTicket, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"lock-key"}, Mode: ModeLock, SuspectAfter: time.Minute,
		WaitTTL: 2 * time.Minute, Holder: HolderInput{Producer: "locker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if lockTicket.Ticket.Mode != ModeLock || lockTicket.Ticket.SuspectAfterSeconds != 60 || lockTicket.Ticket.LeaseTTLSeconds != 0 {
		t.Fatalf("lock ticket = %+v", lockTicket.Ticket)
	}
	lockGrant := claim(t, client, lockTicket.Ticket, lockTicket.Token)
	if !lockGrant.Granted || lockGrant.Lease == nil || lockGrant.Lease.Mode != ModeLock ||
		lockGrant.Lease.SuspectAfterSeconds != 60 || !lockGrant.Lease.ExpiresAt.IsZero() {
		t.Fatalf("lock claim = %+v", lockGrant)
	}
}

func TestExpandCannotBypassPendingWaiter(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	mine := acquire(t, client, "mine", "alpha")
	waiter := enqueue(t, client, "waiter", "bravo")
	_, err := client.Expand(context.Background(), ExpandRequest{
		LeaseID: mine.Lease.ID, Token: mine.Token, Resources: []string{"bravo"},
	})
	if !errors.Is(err, ErrQueueRequired) {
		t.Fatalf("expand behind waiter = %v, want ErrQueueRequired", err)
	}
	view, err := client.Get(context.Background(), mine.Lease.ID)
	if err != nil || len(view.Resources) != 1 || view.Resources[0].Resource != "alpha" {
		t.Fatalf("refused expand changed lease: %+v, %v", view, err)
	}
	if _, err := client.CancelWait(context.Background(), CancelWaitRequest{TicketID: waiter.Ticket.ID, Token: waiter.Token}); err != nil {
		t.Fatal(err)
	}
	expanded, err := client.Expand(context.Background(), ExpandRequest{
		LeaseID: mine.Lease.ID, Token: mine.Token, Resources: []string{"bravo"},
	})
	if err != nil {
		t.Fatalf("expand after cancel: %v", err)
	}
	if len(expanded.Added) != 1 || expanded.Added[0] != "bravo" {
		t.Fatalf("expanded = %+v", expanded)
	}
}
