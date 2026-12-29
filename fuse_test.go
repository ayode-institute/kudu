// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// mountSassaby starts a temporary Sassaby mount and returns its path. The test
// is skipped unless KUDU_FUSE_TEST is set, the host has an accessible FUSE
// device, and a sassaby executable can be found.
func mountSassaby(t *testing.T) string {
	t.Helper()
	if os.Getenv("KUDU_FUSE_TEST") == "" {
		t.Skip("set KUDU_FUSE_TEST=1 to run real-mount tests")
	}
	if runtime.GOOS != "linux" {
		t.Skip("real-mount tests require Linux")
	}
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("no accessible /dev/fuse")
	}
	if _, err := exec.LookPath("fusermount3"); err != nil {
		t.Skip("fusermount3 is not installed")
	}
	bin := os.Getenv("SASSABY_BIN")
	if bin == "" {
		var err error
		bin, err = exec.LookPath("sassaby")
		if err != nil {
			t.Skip("sassaby executable not found; set SASSABY_BIN")
		}
	}
	base := t.TempDir()
	mount := filepath.Join(base, "mount")
	backing := filepath.Join(base, "backing")
	if err := os.Mkdir(mount, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(backing, 0700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	cmd := exec.Command(bin, "mount", mount, "--source", backing)
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sassaby: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		_ = exec.Command("fusermount3", "-u", mount).Run()
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := OpenSassaby(mount, Options{}); err == nil {
			return mount
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("sassaby mount did not become ready: %s", logs.String())
	return ""
}

func TestRealMountLeaseLifecycle(t *testing.T) {
	root := mountSassaby(t)
	historyDir := filepath.Join(t.TempDir(), "history")
	client, err := OpenSassaby(root, Options{HistoryDir: historyDir})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := client.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	grant, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha", "bravo"},
		TTL:       10 * time.Minute,
		Holder:    HolderInput{Producer: "worker-1", Subject: "job-42"},
		Purpose:   "real mount lifecycle",
	})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if grant.Token == "" || grant.Lease.ID == "" {
		t.Fatal("acquisition returned no token or lease id")
	}

	other, err := OpenSassaby(root, Options{HistoryDir: historyDir})
	if err != nil {
		t.Fatalf("open second client: %v", err)
	}
	_, err = other.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"},
		TTL:       10 * time.Minute,
		Holder:    HolderInput{Producer: "worker-2"},
	})
	var denied *DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("second acquire = %v, want DeniedError", err)
	}

	verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID, Resources: []string{"bravo"}})
	if err != nil || !verified.Verified {
		t.Fatalf("verify = %+v, %v", verified, err)
	}
	status, err := client.Status(context.Background(), StatusRequest{})
	if err != nil || len(status.Leases) != 1 {
		t.Fatalf("status = %+v, %v", status, err)
	}
	history, err := client.History(context.Background(), HistoryRequest{Day: time.Now().UTC()})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history) < 2 {
		t.Fatalf("history has %d rows", len(history))
	}
	if names := flatSegmentFiles(t, historyDir); len(names) == 0 {
		t.Fatal("real-mount history did not write a flat segment")
	}
	explanation, err := client.Explain(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	if len(explanation.Transitions) != 1 || explanation.Transitions[0].Op != "acquire" {
		t.Fatalf("explain = %+v", explanation)
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if !report.OK {
		t.Fatalf("doctor findings = %v", report.Findings)
	}

	if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token}); err != nil {
		t.Fatalf("release: %v", err)
	}
	verified, err = client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID})
	if err != nil || verified.Verified {
		t.Fatalf("verify after release = %+v, %v", verified, err)
	}
}

func TestRealMountConcurrentAcquire(t *testing.T) {
	root := mountSassaby(t)
	historyDir := filepath.Join(t.TempDir(), "history")
	client, err := OpenSassaby(root, Options{HistoryDir: historyDir})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := client.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	const contenders = 6
	var wg sync.WaitGroup
	granted := make(chan Grant, contenders)
	denied := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			other, err := OpenSassaby(root, Options{HistoryDir: historyDir})
			if err != nil {
				denied <- err
				return
			}
			grant, err := other.Acquire(context.Background(), AcquireRequest{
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

func TestRealMountQueueFIFO(t *testing.T) {
	root := mountSassaby(t)
	historyDir := filepath.Join(t.TempDir(), "history")
	configPath := filepath.Join(t.TempDir(), "config.json")
	client, err := OpenSassaby(root, Options{HistoryDir: historyDir, ConfigPath: configPath})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := client.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	holder, err := client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "holder"},
	})
	if err != nil {
		t.Fatalf("holder acquire: %v", err)
	}
	w1, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "worker-1"},
	})
	if err != nil {
		t.Fatalf("enqueue w1: %v", err)
	}
	w2, err := client.Enqueue(context.Background(), EnqueueRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "worker-2"},
	})
	if err != nil {
		t.Fatalf("enqueue w2: %v", err)
	}
	_, err = client.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"}, TTL: 10 * time.Minute,
		Holder: HolderInput{Producer: "direct"},
	})
	if !errors.Is(err, ErrQueueRequired) {
		t.Fatalf("direct acquire behind queue = %v, want ErrQueueRequired", err)
	}
	if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: holder.Lease.ID, Token: holder.Token}); err != nil {
		t.Fatalf("release holder: %v", err)
	}
	pending, err := client.Claim(context.Background(), ClaimRequest{TicketID: w2.Ticket.ID, Token: w2.Token})
	if err != nil || pending.Granted || pending.WaitersAhead != 1 {
		t.Fatalf("second claim = %+v, %v; want pending behind w1", pending, err)
	}
	first, err := client.Claim(context.Background(), ClaimRequest{TicketID: w1.Ticket.ID, Token: w1.Token})
	if err != nil || !first.Granted {
		t.Fatalf("first claim = %+v, %v", first, err)
	}
	pending, err = client.Claim(context.Background(), ClaimRequest{TicketID: w2.Ticket.ID, Token: w2.Token})
	if err != nil || pending.Granted || len(pending.Blockers) == 0 {
		t.Fatalf("second claim behind first lease = %+v, %v", pending, err)
	}
	if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: first.Lease.ID, Token: first.Token}); err != nil {
		t.Fatalf("release first: %v", err)
	}
	second, err := client.Claim(context.Background(), ClaimRequest{TicketID: w2.Ticket.ID, Token: w2.Token})
	if err != nil || !second.Granted {
		t.Fatalf("second claim after release = %+v, %v", second, err)
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil || !report.OK {
		t.Fatalf("doctor = %+v, %v", report, err)
	}
}

func TestRealMountConcurrentQueueEnqueue(t *testing.T) {
	root := mountSassaby(t)
	historyDir := filepath.Join(t.TempDir(), "history")
	configPath := filepath.Join(t.TempDir(), "config.json")
	client, err := OpenSassaby(root, Options{HistoryDir: historyDir, ConfigPath: configPath})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := client.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	const contenders = 6
	var wg sync.WaitGroup
	results := make(chan EnqueueResult, contenders)
	errs := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			other, err := OpenSassaby(root, Options{HistoryDir: historyDir, ConfigPath: configPath})
			if err != nil {
				errs <- err
				return
			}
			result, err := other.Enqueue(context.Background(), EnqueueRequest{
				Resources: []string{"alpha"}, TTL: 10 * time.Minute, WaitTTL: 10 * time.Minute,
				Holder: HolderInput{Producer: "worker-" + string(rune('a'+n))},
			})
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent enqueue: %v", err)
	}
	tokens := make(map[string]string)
	for result := range results {
		tokens[result.Ticket.ID] = result.Token
	}
	if len(tokens) != contenders {
		t.Fatalf("queue tickets = %d, want %d", len(tokens), contenders)
	}
	status, err := client.Status(context.Background(), StatusRequest{IncludeIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Waiters) != contenders {
		t.Fatalf("status waiters = %d, want %d", len(status.Waiters), contenders)
	}
	for i, waiter := range status.Waiters {
		if waiter.Position != i+1 {
			t.Fatalf("waiter %d position = %d", i, waiter.Position)
		}
		if tokens[waiter.ID] == "" {
			t.Fatalf("waiter %s has no matching token", waiter.ID)
		}
	}
	head := status.Waiters[0]
	grant, err := client.Claim(context.Background(), ClaimRequest{TicketID: head.ID, Token: tokens[head.ID]})
	if err != nil || !grant.Granted {
		t.Fatalf("head claim = %+v, %v", grant, err)
	}
	for _, waiter := range status.Waiters[1:] {
		pending, err := client.Claim(context.Background(), ClaimRequest{TicketID: waiter.ID, Token: tokens[waiter.ID]})
		if err != nil {
			t.Fatalf("pending claim %s: %v", waiter.ID, err)
		}
		if pending.Granted || (pending.WaitersAhead == 0 && len(pending.Blockers) == 0) {
			t.Fatalf("later waiter %s = %+v, want pending behind the queue or lease", waiter.ID, pending)
		}
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil || !report.OK {
		t.Fatalf("doctor = %+v, %v", report, err)
	}
}
