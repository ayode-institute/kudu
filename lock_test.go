// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func acquireLock(t *testing.T, client *Client, producer string, window time.Duration, resources ...string) Grant {
	t.Helper()
	return acquireLockAs(t, client, HolderInput{Producer: producer, Subject: "agentlog:test#1"}, window, resources...)
}

func acquireLockAs(t *testing.T, client *Client, holder HolderInput, window time.Duration, resources ...string) Grant {
	t.Helper()
	grant, err := client.Acquire(context.Background(), AcquireRequest{
		Resources:    resources,
		Mode:         ModeLock,
		SuspectAfter: window,
		Holder:       holder,
		Purpose:      "agent log",
	})
	if err != nil {
		t.Fatalf("acquire lock %s: %v", holder.Producer, err)
	}
	return grant
}

func viewOf(t *testing.T, client *Client, leaseID string) LeaseView {
	t.Helper()
	status, err := client.Status(context.Background(), StatusRequest{LeaseID: leaseID})
	if err != nil {
		t.Fatalf("status %s: %v", leaseID, err)
	}
	if len(status.Leases) != 1 {
		t.Fatalf("lease %s has %d views, want 1", leaseID, len(status.Leases))
	}
	return status.Leases[0]
}

// Time makes a lock suspect; it never makes it free. A second acquirer is
// denied even after the window, and Doctor reports the suspect count rather
// than an expiry.
func TestLockIsNotFreedByTime(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	grant := acquireLock(t, client, "blesbok", time.Minute, "agentlog:test#1")

	*clock = clock.Add(2 * time.Minute)
	view := viewOf(t, client, grant.Lease.ID)
	if !view.Valid || view.Expired || !view.Suspect {
		t.Fatalf("lock view = valid %v expired %v suspect %v, want valid, not expired, suspect", view.Valid, view.Expired, view.Suspect)
	}
	if view.Status != "suspect" {
		t.Fatalf("status = %q, want suspect", view.Status)
	}

	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:test#1"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "second"},
	})
	var denied *DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("second acquire = %v, want denied", err)
	}
	if len(denied.Blockers) != 1 || denied.Blockers[0].Mode != ModeLock || denied.Blockers[0].Status != "suspect" {
		t.Fatalf("blockers = %+v, want one suspect lock", denied.Blockers)
	}
	explanation, err := client.Explain(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	var suspected bool
	for _, row := range explanation.Transitions {
		if row.Op == "suspect" {
			suspected = true
		}
	}
	if !suspected {
		t.Fatal("the observing mutation recorded no suspect row")
	}

	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Expired != 0 || report.Suspect != 1 {
		t.Fatalf("doctor expired=%d suspect=%d, want 0 and 1", report.Expired, report.Suspect)
	}
}

// A reclaim breaks only the named suspect blocker, and breaks and grants in one
// commit. The old token stops working.
func TestReclaimBreaksSuspectLockAtomically(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	old := acquireLockAs(t, client, HolderInput{
		Producer: "blesbok",
		Subject:  "agentlog:test#1",
		Process:  &Process{Host: "alpha-host", PID: 1073741824, BootID: "boot-test", StartTicks: 1},
	}, time.Minute, "agentlog:test#1")

	*clock = clock.Add(2 * time.Minute)
	if _, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:test#1"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "blesbok-next"},
		Reclaim:   &Reclaim{LeaseID: old.Lease.ID, Evidence: Evidence{Kind: EvidenceOperator}},
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("operator reclaim = %v, want ErrInvalidRequest; an operator must use Break", err)
	}
	grant, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:test#1"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "blesbok-next", Subject: "agentlog:test#1"},
		Reclaim: &Reclaim{
			LeaseID:  old.Lease.ID,
			Evidence: Evidence{Kind: EvidenceProcessGone, Detail: "pid 4242 is gone"},
		},
	})
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if grant.Lease.ID == old.Lease.ID {
		t.Fatal("reclaim returned the broken lock")
	}
	status, err := client.Status(context.Background(), StatusRequest{LeaseID: old.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Leases) != 0 {
		t.Fatalf("broken lock still listed: %+v", status.Leases)
	}
	if _, err := client.Renew(context.Background(), RenewRequest{LeaseID: old.Lease.ID, Token: old.Token}); !errors.Is(err, ErrLeaseNotFound) {
		t.Fatalf("renewing a broken lock = %v, want ErrLeaseNotFound", err)
	}

	explanation, err := client.Explain(context.Background(), old.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	if explanation.Lease != nil {
		t.Fatal("a broken lock still has a live view")
	}
	var broke bool
	for _, row := range explanation.Transitions {
		if row.Op == "break" {
			broke = true
			if row.Evidence == nil || row.Evidence.Kind != EvidenceProcessGone || !row.Evidence.Verified {
				t.Fatalf("break row evidence = %+v, want a verified process-gone", row.Evidence)
			}
			if row.By == nil || row.By.Producer != "blesbok-next" {
				t.Fatalf("break row actor = %+v", row.By)
			}
		}
	}
	if !broke {
		t.Fatal("history has no break row")
	}
}

// A reclaim of a lock that has not gone suspect is refused, and the lock stays.
func TestReclaimRefusesAHeldLock(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	self := currentProcess()
	held := acquireLockAs(t, client, HolderInput{Producer: "blesbok", Process: &self}, time.Minute, "agentlog:test#1")

	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:test#1"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "second"},
		Reclaim:   &Reclaim{LeaseID: held.Lease.ID, Evidence: Evidence{Kind: EvidenceProcessGone}},
	})
	if !errors.Is(err, ErrLockNotSuspect) {
		t.Fatalf("reclaim of a held lock = %v, want ErrLockNotSuspect", err)
	}
	if view := viewOf(t, client, held.Lease.ID); view.Suspect {
		t.Fatal("the refused reclaim changed the lock")
	}
}

// A reclaim that cannot clear every blocker must not break the named lock: the
// break and the grant are one commit.
func TestReclaimRefusesAnotherBlockerWithoutBreaking(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	alpha := acquireLock(t, client, "blesbok", time.Minute, "agentlog:alpha")
	acquireLock(t, client, "other", time.Hour, "agentlog:bravo")

	*clock = clock.Add(2 * time.Minute)
	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:alpha", "agentlog:bravo"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "third"},
		Reclaim:   &Reclaim{LeaseID: alpha.Lease.ID, Evidence: Evidence{Kind: EvidenceProcessGone}},
	})
	var denied *DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("reclaim with another blocker = %v, want denied", err)
	}
	if view := viewOf(t, client, alpha.Lease.ID); !view.Suspect {
		t.Fatal("the refused reclaim did not leave the named lock suspect")
	}
	explanation, err := client.Explain(context.Background(), alpha.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range explanation.Transitions {
		if row.Op == "break" {
			t.Fatal("the refused reclaim recorded a break")
		}
	}
}

// A heartbeat clears suspect without changing the lock's identity.
func TestLockRenewClearsSuspect(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	grant := acquireLock(t, client, "blesbok", time.Minute, "agentlog:test#1")

	*clock = clock.Add(2 * time.Minute)
	renewed, err := client.Renew(context.Background(), RenewRequest{LeaseID: grant.Lease.ID, Token: grant.Token})
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if renewed.Lease.Status != "held" {
		t.Fatalf("renewed status = %q, want held", renewed.Lease.Status)
	}
	verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !verified.Verified || verified.Suspect {
		t.Fatalf("verify = verified %v suspect %v, want verified and not suspect", verified.Verified, verified.Suspect)
	}
	if _, err := client.Renew(context.Background(), RenewRequest{LeaseID: grant.Lease.ID, Token: grant.Token, TTL: time.Minute}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("lock renew with a ttl = %v, want ErrInvalidRequest", err)
	}
}

// A held lock can be broken only by a named operator decision; a suspect lock
// accepts the proof kinds.
func TestBreakNeedsOperatorEvidenceWhileHeld(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	held := acquireLock(t, client, "blesbok", time.Minute, "agentlog:test#1")

	_, err := client.Break(context.Background(), BreakRequest{
		LeaseID:  held.Lease.ID,
		Evidence: Evidence{Kind: EvidenceProcessGone, Detail: "supposedly gone"},
		By:       HolderInput{Producer: "operator"},
	})
	if !errors.Is(err, ErrLockNotSuspect) {
		t.Fatalf("break of a held lock = %v, want ErrLockNotSuspect", err)
	}

	result, err := client.Break(context.Background(), BreakRequest{
		LeaseID:  held.Lease.ID,
		Evidence: Evidence{Kind: EvidenceOperator, Detail: "operator confirmed the writer is gone"},
		By:       HolderInput{Producer: "operator", Subject: "david"},
		Reason:   "wedged writer",
	})
	if err != nil {
		t.Fatalf("operator break: %v", err)
	}
	if result.Lease.ID != held.Lease.ID {
		t.Fatalf("broke %s, want %s", result.Lease.ID, held.Lease.ID)
	}
	explanation, err := client.Explain(context.Background(), held.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, row := range explanation.Transitions {
		if row.Op == "break" {
			found = true
			if row.Evidence == nil || row.Evidence.Kind != EvidenceOperator {
				t.Fatalf("evidence = %+v", row.Evidence)
			}
		}
	}
	if !found {
		t.Fatal("operator break left no history")
	}
}

// A lock is exclusive: it cannot be acquired over a resource whose policy
// allows more than one holder.
func TestLockRequiresExclusiveCapacity(t *testing.T) {
	client, fake, _ := testClient(t)
	mustInit(t, client)
	st, version, err := client.load()
	if err != nil {
		t.Fatal(err)
	}
	st.Policy.Capacity = map[string]int{"shared": 2}
	data, err := encodeState(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fake.CAS(statePath, version, data); err != nil {
		t.Fatal(err)
	}
	_, err = client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"shared"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "blesbok"},
	})
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("lock over capacity 2 = %v, want a capacity refusal", err)
	}
}

// A lease and a lock share one resource namespace: the lease blocks until it
// expires, and the lock then evicts it in the acquiring commit.
func TestLockWaitsOutALease(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	lease := acquire(t, client, "builder", "agentlog:test#1")

	if _, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:test#1"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "blesbok"},
	}); !errors.Is(err, ErrDenied) {
		t.Fatalf("lock over a live lease = %v, want denied", err)
	}
	*clock = clock.Add(11 * time.Minute)
	if _, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:test#1"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "blesbok"},
	}); err != nil {
		t.Fatalf("lock after the lease expired: %v", err)
	}
	if status, _ := client.Status(context.Background(), StatusRequest{LeaseID: lease.Lease.ID}); len(status.Leases) != 0 {
		t.Fatal("the expired lease is still listed")
	}
}

// Explain tells an operator what would be accepted as proof.
func TestExplainNamesReclaimEvidence(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	grant := acquireLock(t, client, "blesbok", time.Minute, "agentlog:test#1")

	held, err := client.Explain(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	if held.Reclaim == nil || !held.Reclaim.Allowed {
		t.Fatalf("held reclaim guidance = %+v", held.Reclaim)
	}
	if len(held.Reclaim.Evidence) != 2 || held.Reclaim.Evidence[0] != EvidenceProcessGone {
		t.Fatalf("held evidence = %v, want the two verifiable proofs", held.Reclaim.Evidence)
	}

	*clock = clock.Add(2 * time.Minute)
	suspect, err := client.Explain(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	if suspect.Reclaim == nil || !suspect.Reclaim.Allowed {
		t.Fatalf("suspect reclaim guidance = %+v", suspect.Reclaim)
	}
	if len(suspect.Reclaim.Evidence) != 4 {
		t.Fatalf("suspect evidence = %v, want all four kinds", suspect.Reclaim.Evidence)
	}
}

// Kudu verifies the proof it can check itself: a changed boot on the same host,
// or an absent PID on the same boot. Everything else stays an attestation.
func TestVerifyEvidenceChecksOnlySameHostProof(t *testing.T) {
	self := Process{Host: "alpha-host", BootID: "boot-b"}
	if !verifyEvidence(EvidenceBootChanged, Process{Host: "alpha-host", BootID: "boot-a"}, self) {
		t.Fatal("a changed boot on the same host was not verified")
	}
	for _, holder := range []Process{
		{Host: "other-host", BootID: "boot-a"},
		{Host: "alpha-host", BootID: "boot-b"},
		{Host: "alpha-host", BootID: ""},
	} {
		if verifyEvidence(EvidenceBootChanged, holder, self) {
			t.Fatalf("boot-changed verified for %+v", holder)
		}
	}
	gone := Process{Host: "alpha-host", BootID: "boot-b", PID: 1073741824, StartTicks: 1}
	if !verifyEvidence(EvidenceProcessGone, gone, self) {
		t.Fatal("an absent PID on the same boot was not verified")
	}
	otherBoot := gone
	otherBoot.BootID = "boot-a"
	if verifyEvidence(EvidenceProcessGone, otherBoot, self) {
		t.Fatal("process-gone was verified across a boot")
	}
	if verifyEvidence(EvidenceOperator, gone, self) {
		t.Fatal("operator evidence must remain an attestation")
	}
}

// Verified proof is stronger than the suspect clock: a held lock whose holder is
// provably gone can be reclaimed at once, without waiting out the window.
func TestReclaimBreaksAHeldLockWithVerifiedProof(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	held := acquireLockAs(t, client, HolderInput{
		Producer: "dead-blesbok",
		Process:  &Process{Host: "alpha-host", PID: 1073741824, BootID: "boot-test", StartTicks: 1},
	}, time.Hour, "agentlog:test#1")

	grant, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"agentlog:test#1"},
		Mode:      ModeLock,
		Holder:    HolderInput{Producer: "heir"},
		Reclaim:   &Reclaim{LeaseID: held.Lease.ID, Evidence: Evidence{Kind: EvidenceProcessGone}},
	})
	if err != nil {
		t.Fatalf("verified reclaim of a held lock: %v", err)
	}
	if grant.Lease.ID == held.Lease.ID {
		t.Fatal("reclaim returned the broken lock")
	}
	explanation, err := client.Explain(context.Background(), held.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	var broke bool
	for _, row := range explanation.Transitions {
		if row.Op == "break" {
			broke = true
			if row.Evidence == nil || !row.Evidence.Verified {
				t.Fatalf("break evidence = %+v, want verified", row.Evidence)
			}
		}
	}
	if !broke {
		t.Fatal("history has no break row")
	}
}
