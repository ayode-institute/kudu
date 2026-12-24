// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func testClient(t *testing.T) (*Client, *fakeBackend, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	clock := &now
	fake := newFakeBackend()
	client := New(fake, Options{
		Now:        func() time.Time { return *clock },
		Process:    Process{Host: "alpha-host", PID: 4242, UID: 1000, GID: 1000, BootID: "boot-test"},
		MaxRetries: 5,
		RetryDelay: time.Millisecond,
	})
	return client, fake, clock
}

func mustInit(t *testing.T, client *Client) {
	t.Helper()
	if _, err := client.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
}

func acquire(t *testing.T, client *Client, producer string, resources ...string) Grant {
	t.Helper()
	grant, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: resources,
		TTL:       10 * time.Minute,
		Holder:    HolderInput{Producer: producer, Subject: "job-42"},
		Purpose:   "test",
	})
	if err != nil {
		t.Fatalf("acquire %s: %v", producer, err)
	}
	return grant
}

func TestLifecycle(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha", "bravo")
	if grant.Token == "" || grant.Lease.ID == "" {
		t.Fatal("acquisition returned no token or lease id")
	}
	if len(grant.Lease.Resources) != 2 {
		t.Fatalf("resources = %d, want 2", len(grant.Lease.Resources))
	}
	if grant.Lease.Resources[0].Fence == 0 || grant.Lease.Resources[1].Fence == 0 {
		t.Fatal("grants have no fence")
	}

	verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID, Resources: []string{"alpha"}})
	if err != nil || !verified.Verified {
		t.Fatalf("verify = %+v, %v", verified, err)
	}

	status, err := client.Status(context.Background(), StatusRequest{})
	if err != nil || len(status.Leases) != 1 || !status.Leases[0].Valid {
		t.Fatalf("status = %+v, %v", status, err)
	}

	*clock = clock.Add(5 * time.Minute)
	renewed, err := client.Renew(context.Background(), RenewRequest{LeaseID: grant.Lease.ID, Token: grant.Token, TTL: 10 * time.Minute})
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if renewed.Lease.RenewalCount != 1 {
		t.Fatalf("renewal count = %d, want 1", renewed.Lease.RenewalCount)
	}

	released, err := client.Release(context.Background(), ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token})
	if err != nil {
		t.Fatalf("release: %v", err)
	}
	if released.Lease.ID != grant.Lease.ID {
		t.Fatalf("released lease = %q, want %q", released.Lease.ID, grant.Lease.ID)
	}
	if released.HoldMillis != int64(5*time.Minute/time.Millisecond) {
		t.Fatalf("hold millis = %d", released.HoldMillis)
	}

	history, err := client.History(context.Background(), HistoryRequest{Day: *clock})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	ops := make([]string, 0, len(history))
	for _, row := range history {
		ops = append(ops, row.Op)
	}
	if strings.Join(ops, ",") != "genesis,acquire,renew,release" {
		t.Fatalf("history ops = %v", ops)
	}

	explanation, err := client.Explain(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	if len(explanation.Transitions) != 3 {
		t.Fatalf("explain transitions = %d, want 3", len(explanation.Transitions))
	}
	if explanation.Transitions[0].Holder.Producer != "worker-1" {
		t.Fatalf("holder = %q", explanation.Transitions[0].Holder.Producer)
	}

	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if !report.OK {
		t.Fatalf("doctor findings = %v", report.Findings)
	}
}

func TestDeniedAndAllOrNothing(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	first := acquire(t, client, "worker-1", "alpha")
	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"},
		TTL:       10 * time.Minute,
		Holder:    HolderInput{Producer: "worker-2"},
	})
	var denied *DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("second acquire = %v, want DeniedError", err)
	}
	if denied.Blockers[0].LeaseID != first.Lease.ID {
		t.Fatalf("blocker = %q, want %q", denied.Blockers[0].LeaseID, first.Lease.ID)
	}

	// A set that includes a held resource is refused as a whole.
	acquire(t, client, "worker-1", "bravo")
	_, err = client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha", "bravo"},
		TTL:       10 * time.Minute,
		Holder:    HolderInput{Producer: "worker-3"},
	})
	if !errors.As(err, &denied) {
		t.Fatalf("set acquire = %v, want DeniedError", err)
	}
}

func TestLazyEviction(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	first := acquire(t, client, "worker-1", "alpha")
	*clock = clock.Add(11 * time.Minute)
	second := acquire(t, client, "worker-2", "alpha")
	if second.Lease.ID == first.Lease.ID {
		t.Fatal("second acquisition reused the lease id")
	}
	verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: first.Lease.ID})
	if err != nil {
		t.Fatalf("verify first: %v", err)
	}
	if verified.Verified {
		t.Fatal("expired lease still verifies")
	}
	history, err := client.History(context.Background(), HistoryRequest{Day: *clock})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	found := false
	for _, row := range history {
		if row.Op == "expire" && row.LeaseID == first.Lease.ID && row.By != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("no expiry row in %v", history)
	}
}

func TestTokenAndShrink(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha", "bravo")
	if _, err := client.Renew(context.Background(), RenewRequest{LeaseID: grant.Lease.ID, Token: "wrong"}); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("renew wrong token = %v", err)
	}
	shrunk, err := client.Shrink(context.Background(), ShrinkRequest{LeaseID: grant.Lease.ID, Token: grant.Token, Resources: []string{"bravo"}})
	if err != nil {
		t.Fatalf("shrink: %v", err)
	}
	if shrunk.Released || shrunk.Lease == nil || len(shrunk.Lease.Resources) != 1 || shrunk.Lease.Resources[0].Resource != "alpha" {
		t.Fatalf("shrink result = %+v", shrunk)
	}
	verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID, Resources: []string{"bravo"}})
	if err != nil || verified.Verified {
		t.Fatalf("verify dropped resource = %+v, %v", verified, err)
	}
	ended, err := client.Shrink(context.Background(), ShrinkRequest{LeaseID: grant.Lease.ID, Token: grant.Token, Resources: []string{"alpha"}})
	if err != nil {
		t.Fatalf("shrink last: %v", err)
	}
	if !ended.Released {
		t.Fatal("dropping the last resource did not end the lease")
	}
}

func TestConcurrentAcquire(t *testing.T) {
	client, fake, _ := testClient(t)
	mustInit(t, client)
	fake.casDelay = time.Millisecond
	const contenders = 12
	var wg sync.WaitGroup
	granted := make(chan Grant, contenders)
	denied := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			grant, err := client.Acquire(context.Background(), AcquireRequest{
				Resources: []string{"alpha"},
				TTL:       10 * time.Minute,
				Holder:    HolderInput{Producer: "worker-" + string(rune('a'+n))},
			})
			if err != nil {
				denied <- err
				return
			}
			granted <- grant
		}(i)
	}
	wg.Wait()
	close(granted)
	close(denied)
	count := 0
	for range granted {
		count++
	}
	if count != 1 {
		t.Fatalf("granted %d leases, want exactly 1", count)
	}
	for err := range denied {
		if !errors.Is(err, ErrDenied) {
			t.Fatalf("denied with %v, want ErrDenied", err)
		}
	}
	status, err := client.Status(context.Background(), StatusRequest{})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(status.Leases) != 1 {
		t.Fatalf("state holds %d leases, want 1", len(status.Leases))
	}
}

func TestHistoryAppendFailureAndRepair(t *testing.T) {
	client, fake, _ := testClient(t)
	mustInit(t, client)
	fake.failAppend = errors.New("append unavailable")
	grant := acquire(t, client, "worker-1", "alpha")
	if grant.HistoryError == "" {
		t.Fatal("failed history append was not reported")
	}
	fake.failAppend = nil
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if len(report.Missing) == 0 {
		t.Fatal("doctor did not report the missing row")
	}
	fixed, err := client.Doctor(context.Background(), DoctorOptions{Fix: true})
	if err != nil {
		t.Fatalf("doctor fix: %v", err)
	}
	if fixed.Fixed == 0 || !fixed.OK {
		t.Fatalf("doctor fix = %+v", fixed)
	}
	history, err := client.History(context.Background(), HistoryRequest{LeaseID: grant.Lease.ID})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history) != 1 || history[0].Op != "acquire" {
		t.Fatalf("history = %+v", history)
	}
}

func TestStartTicks(t *testing.T) {
	fields := []string{
		"S", "1", "1", "1", "0", "-1", "4194304",
		"0", "0", "0", "0", "0", "0", "0", "0",
		"20", "0", "1", "0", "123456",
	}
	line := "123 (cmd with ) paren) " + strings.Join(fields, " ") + "\n"
	path := t.TempDir() + "/stat"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	ticks, err := startTicks(path)
	if err != nil {
		t.Fatalf("startTicks: %v", err)
	}
	if ticks != 123456 {
		t.Fatalf("ticks = %d, want 123456", ticks)
	}
}

// The id is a bearer capability: the store mints it inside the acquiring
// transaction, orders it by the document sequence, and never accepts one.
func TestLeaseIDIsMintedByTheStore(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	first := acquire(t, client, "worker-1", "alpha")
	if !strings.HasPrefix(first.Lease.ID, "lse_") || strings.Count(first.Lease.ID, "_") < 2 {
		t.Fatalf("id = %q, want lse_<seq>_<random>", first.Lease.ID)
	}
	if first.Token == "" {
		t.Fatal("acquisition returned no token")
	}
	second := acquire(t, client, "worker-2", "bravo")
	if second.Lease.ID == first.Lease.ID {
		t.Fatal("two acquisitions were given the same id")
	}
}

// A listing anyone can read must not enumerate ids; a holder sees its own, an
// explicit operator listing sees all, and asking by id keeps that id.
func TestStatusHidesForeignLeaseIDs(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	worker := acquire(t, client, "worker-1", "alpha")
	other := acquire(t, client, "worker-2", "bravo")

	status, err := client.Status(context.Background(), StatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, lease := range status.Leases {
		if lease.ID != "" {
			t.Fatalf("a foreign id leaked: %q", lease.ID)
		}
		if lease.TokenHash != "" {
			t.Fatal("a token hash leaked")
		}
	}

	own, err := client.Status(context.Background(), StatusRequest{Holder: &HolderMatch{Producer: "worker-1"}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, lease := range own.Leases {
		if lease.ID == worker.Lease.ID {
			found = true
		}
		if lease.ID == other.Lease.ID {
			t.Fatal("another holder's id leaked through a holder listing")
		}
	}
	if !found {
		t.Fatal("the holder could not see its own id")
	}

	all, err := client.Status(context.Background(), StatusRequest{IncludeIDs: true})
	if err != nil || len(all.Leases) != 2 {
		t.Fatalf("operator listing = %d leases, %v", len(all.Leases), err)
	}
	for _, lease := range all.Leases {
		if lease.ID == "" {
			t.Fatal("IncludeIDs still redacted an id")
		}
	}

	one, err := client.Status(context.Background(), StatusRequest{LeaseID: worker.Lease.ID})
	if err != nil || len(one.Leases) != 1 || one.Leases[0].ID != worker.Lease.ID {
		t.Fatalf("by-id listing = %+v, %v", one, err)
	}
}

// Get returns the whole node a caller already has the id for, without the token
// hash, and never enumerates.
func TestGetReturnsTheWholeNode(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha", "bravo")

	view, err := client.Get(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.ID != grant.Lease.ID || len(view.Resources) != 2 || view.Holder.Producer != "worker-1" {
		t.Fatalf("node = %+v", view)
	}
	if view.Resources[0].Fence == 0 {
		t.Fatal("node carried no fence")
	}
	if view.TokenHash != "" {
		t.Fatal("the token hash leaked through Get")
	}
	if !view.Valid || view.RemainingSeconds <= 0 {
		t.Fatalf("validity = %v, remaining %d", view.Valid, view.RemainingSeconds)
	}

	if _, err := client.Get(context.Background(), "lse_missing"); !errors.Is(err, ErrLeaseNotFound) {
		t.Fatalf("missing lease = %v, want ErrLeaseNotFound", err)
	}
}

// Expanding a lease keeps the existing grants, fences and expiry, adds the new
// resources, and records one expand transition. Re-adding a shrunk resource is
// allowed when it is free again.
func TestExpandAddsResourcesAndPreservesExisting(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha")
	alphaFence := grant.Lease.Resources[0].Fence
	expires := grant.Lease.ExpiresAt
	*clock = clock.Add(5 * time.Minute)

	expanded, err := client.Expand(context.Background(), ExpandRequest{
		LeaseID: grant.Lease.ID, Token: grant.Token, Resources: []string{"bravo"},
	})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if len(expanded.Added) != 1 || expanded.Added[0] != "bravo" {
		t.Fatalf("added = %v, want bravo", expanded.Added)
	}
	if expanded.Lease.ID != grant.Lease.ID {
		t.Fatalf("lease id changed: %q", expanded.Lease.ID)
	}
	if !expanded.Lease.ExpiresAt.Equal(expires) {
		t.Fatalf("expand changed the expiry: %v -> %v", expires, expanded.Lease.ExpiresAt)
	}
	if len(expanded.Lease.Resources) != 2 {
		t.Fatalf("resources = %+v, want alpha and bravo", expanded.Lease.Resources)
	}
	if expanded.Lease.Resources[0].Resource != "alpha" || expanded.Lease.Resources[0].Fence != alphaFence {
		t.Fatalf("existing grant changed: %+v", expanded.Lease.Resources[0])
	}
	if expanded.Lease.Resources[1].Resource != "bravo" || expanded.Lease.Resources[1].Fence == 0 {
		t.Fatalf("new grant = %+v", expanded.Lease.Resources[1])
	}
	for _, resource := range []string{"alpha", "bravo"} {
		verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID, Resources: []string{resource}})
		if err != nil || !verified.Verified {
			t.Fatalf("verify %s = %+v, %v", resource, verified, err)
		}
	}

	history, err := client.History(context.Background(), HistoryRequest{LeaseID: grant.Lease.ID})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	var expandRow *Transition
	for index := range history {
		if history[index].Op == "expand" {
			expandRow = &history[index]
		}
	}
	if expandRow == nil {
		t.Fatalf("no expand row in %+v", history)
	}
	if strings.Join(expandRow.Resources, ",") != "bravo" || strings.Join(expandRow.Remaining, ",") != "alpha,bravo" {
		t.Fatalf("expand row = %+v", expandRow)
	}
	if expandRow.Fence["bravo"] == 0 || expandRow.Holder == nil || expandRow.Holder.Producer != "worker-1" {
		t.Fatalf("expand row evidence = %+v", expandRow)
	}

	// A shrunk resource can be added back while it is free.
	if _, err := client.Shrink(context.Background(), ShrinkRequest{LeaseID: grant.Lease.ID, Token: grant.Token, Resources: []string{"bravo"}}); err != nil {
		t.Fatalf("shrink: %v", err)
	}
	again, err := client.Expand(context.Background(), ExpandRequest{LeaseID: grant.Lease.ID, Token: grant.Token, Resources: []string{"bravo"}})
	if err != nil {
		t.Fatalf("re-expand: %v", err)
	}
	if len(again.Added) != 1 || again.Added[0] != "bravo" {
		t.Fatalf("re-added = %v", again.Added)
	}
}

// Expansion is all-or-nothing: a resource held by a sibling fails the whole
// request and leaves the caller's lease exactly as it was.
func TestExpandDeniesAndLeavesTheLeaseUnchanged(t *testing.T) {
	client, _, _ := testClient(t)
	mustInit(t, client)
	mine := acquire(t, client, "worker-1", "alpha")
	_ = acquire(t, client, "worker-2", "bravo")

	_, err := client.Expand(context.Background(), ExpandRequest{
		LeaseID: mine.Lease.ID, Token: mine.Token, Resources: []string{"bravo", "charlie"},
	})
	var denied *DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expand = %v, want DeniedError", err)
	}
	if len(denied.Blockers) != 1 || denied.Blockers[0].Resource != "bravo" {
		t.Fatalf("blockers = %+v, want bravo", denied.Blockers)
	}
	for _, resource := range []string{"alpha"} {
		verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: mine.Lease.ID, Resources: []string{resource}})
		if err != nil || !verified.Verified {
			t.Fatalf("verify %s = %+v, %v", resource, verified, err)
		}
	}
	for _, resource := range []string{"bravo", "charlie"} {
		verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: mine.Lease.ID, Resources: []string{resource}})
		if err != nil {
			t.Fatal(err)
		}
		if verified.Verified {
			t.Fatalf("the failed expansion left %s held", resource)
		}
	}
}

// A request for resources the lease already holds is a no-op, and the error
// cases match the other token-bearing operations.
func TestExpandNoOpAndErrors(t *testing.T) {
	client, _, clock := testClient(t)
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha")
	historyBefore, err := client.History(context.Background(), HistoryRequest{LeaseID: grant.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	noop, err := client.Expand(context.Background(), ExpandRequest{LeaseID: grant.Lease.ID, Token: grant.Token, Resources: []string{"alpha"}})
	if err != nil {
		t.Fatalf("no-op expand: %v", err)
	}
	if len(noop.Added) != 0 || len(noop.Lease.Resources) != 1 {
		t.Fatalf("no-op result = %+v", noop)
	}
	historyAfter, err := client.History(context.Background(), HistoryRequest{LeaseID: grant.Lease.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(historyAfter) != len(historyBefore) {
		t.Fatalf("no-op appended history: %d -> %d", len(historyBefore), len(historyAfter))
	}
	if _, err := client.Expand(context.Background(), ExpandRequest{LeaseID: grant.Lease.ID, Token: "wrong", Resources: []string{"bravo"}}); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("wrong token = %v", err)
	}
	if _, err := client.Expand(context.Background(), ExpandRequest{LeaseID: "lse_missing", Token: grant.Token, Resources: []string{"bravo"}}); !errors.Is(err, ErrLeaseNotFound) {
		t.Fatalf("unknown lease = %v", err)
	}
	*clock = clock.Add(11 * time.Minute)
	if _, err := client.Expand(context.Background(), ExpandRequest{LeaseID: grant.Lease.ID, Token: grant.Token, Resources: []string{"bravo"}}); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("expired lease = %v", err)
	}
}

// A stale CAS conflict is expected contention: retry with capped exponential
// backoff plus randomized jitter, and only surface the contention when the
// retry budget is exhausted.
func TestRetryBackoffIsExponentialAndJittered(t *testing.T) {
	zero := bytes.NewReader(make([]byte, 8*8))
	client := New(newFakeBackend(), Options{
		RetryDelay:    10 * time.Millisecond,
		RetryMaxDelay: 40 * time.Millisecond,
		Rand:          zero,
	})
	for _, tc := range []struct {
		attempt int
		want    time.Duration
	}{
		{1, 5 * time.Millisecond},
		{2, 10 * time.Millisecond},
		{3, 20 * time.Millisecond},
		{4, 20 * time.Millisecond},
		{8, 20 * time.Millisecond},
	} {
		if got := client.retryDelay(tc.attempt); got != tc.want {
			t.Fatalf("retryDelay(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
	// The jitter offset is derived from the random source: a non-zero value
	// lands strictly above the equal-jitter floor and never above the ceiling.
	raw := make([]byte, 8)
	binary.LittleEndian.PutUint64(raw, 3)
	jittered := New(newFakeBackend(), Options{
		RetryDelay:    10 * time.Millisecond,
		RetryMaxDelay: 40 * time.Millisecond,
		Rand:          bytes.NewReader(append(raw, make([]byte, 7*8)...)),
	})
	got := jittered.retryDelay(1)
	if got <= 5*time.Millisecond || got > 10*time.Millisecond {
		t.Fatalf("jittered retryDelay(1) = %v, want (5ms, 10ms]", got)
	}
}

func TestStaleCASRetriesThenSucceeds(t *testing.T) {
	client, fake, _ := testClient(t)
	mustInit(t, client)
	fake.staleCAS = 2
	grant := acquire(t, client, "worker-1", "alpha")
	if grant.Lease.ID == "" || fake.casCalls != 3 {
		t.Fatalf("grant=%+v casCalls=%d, want success after 3 CAS attempts", grant, fake.casCalls)
	}
}

func TestStaleCASExhaustionReturnsErrContended(t *testing.T) {
	client, fake, _ := testClient(t)
	client.opts.MaxRetries = 2
	client.opts.RetryDelay = time.Microsecond
	client.opts.RetryMaxDelay = time.Microsecond
	mustInit(t, client)
	fake.staleCAS = 100
	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: time.Minute,
		Holder: HolderInput{Producer: "worker-1"},
	})
	if !errors.Is(err, ErrContended) {
		t.Fatalf("err = %v, want ErrContended", err)
	}
	if fake.casCalls != 3 {
		t.Fatalf("casCalls = %d, want MaxRetries+1 = 3", fake.casCalls)
	}
}

func TestNonStaleCASErrorIsNotRetried(t *testing.T) {
	client, fake, _ := testClient(t)
	client.opts.MaxRetries = 5
	mustInit(t, client)
	sentinel := errors.New("mount unavailable")
	fake.casErr = sentinel
	_, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: time.Minute,
		Holder: HolderInput{Producer: "worker-1"},
	})
	if !errors.Is(err, sentinel) || errors.Is(err, ErrContended) {
		t.Fatalf("err = %v, want the non-stale backend error", err)
	}
	if fake.casCalls != 1 {
		t.Fatalf("casCalls = %d, want 1 (no retry for non-stale errors)", fake.casCalls)
	}
}
