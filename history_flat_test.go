// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func testFlatClient(t *testing.T, historyDir string, maxBytes int64, maxRows int) (*Client, *fakeBackend, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	clock := &now
	fake := newFakeBackend()
	client := New(fake, Options{
		Now:                    func() time.Time { return *clock },
		Process:                Process{Host: "alpha-host", PID: 4242, UID: 1000, GID: 1000, BootID: "boot-test"},
		MaxRetries:             5,
		RetryDelay:             time.Millisecond,
		HistoryDir:             historyDir,
		HistorySegmentMaxBytes: maxBytes,
		HistorySegmentMaxRows:  maxRows,
	})
	return client, fake, clock
}

func flatSegmentFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read history dir: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), flatHistoryExtension) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

func readFlatRows(t *testing.T, dir, name string) []Transition {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	rows, err := decodeHistory(data)
	if err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return rows
}

func TestFlatHistoryLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	client, fake, clock := testFlatClient(t, dir, 0, 0)
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha")
	*clock = clock.Add(5 * time.Minute)
	if _, err := client.Renew(context.Background(), RenewRequest{LeaseID: grant.Lease.ID, Token: grant.Token, TTL: 10 * time.Minute}); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token}); err != nil {
		t.Fatalf("release: %v", err)
	}

	history, err := client.History(context.Background(), HistoryRequest{Day: *clock})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	ops := make([]string, 0, len(history))
	for _, row := range history {
		ops = append(ops, row.Op)
	}
	if got := strings.Join(ops, ","); got != "genesis,acquire,renew,release" {
		t.Fatalf("history ops = %q", got)
	}
	names := flatSegmentFiles(t, dir)
	if len(names) != 1 || names[0] != "@history-20261211-0001.jsonl" {
		t.Fatalf("flat segments = %v", names)
	}
	if rows := readFlatRows(t, dir, names[0]); len(rows) != 4 {
		t.Fatalf("flat rows = %d, want 4", len(rows))
	}
	// The new history must not be written into the Sassaby lease directory.
	leaseNames, err := fake.List(leaseDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range leaseNames {
		if _, ok := parseHistoryName(name); ok {
			t.Fatalf("legacy Sassaby history was written when HistoryDir is set: %v", leaseNames)
		}
	}

	explanation, err := client.Explain(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	if len(explanation.Transitions) != 3 {
		t.Fatalf("explain transitions = %d, want 3", len(explanation.Transitions))
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if !report.OK || len(report.History) != 1 {
		t.Fatalf("doctor = %+v", report)
	}
	if report.History[0].File != names[0] || report.History[0].Rows != 4 || report.History[0].Version != "" {
		t.Fatalf("doctor history file = %+v", report.History[0])
	}
}

func TestFlatHistoryRotatesByRowsAndPreservesOldSegment(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	client, _, clock := testFlatClient(t, dir, 1<<20, 2)
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha")
	first := flatSegmentFiles(t, dir)
	if len(first) != 1 {
		t.Fatalf("segments after genesis+acquire = %v", first)
	}
	beforeInfo, err := os.Stat(filepath.Join(dir, first[0]))
	if err != nil {
		t.Fatal(err)
	}
	beforeBytes, err := os.ReadFile(filepath.Join(dir, first[0]))
	if err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(time.Minute)
	if _, err := client.Renew(context.Background(), RenewRequest{LeaseID: grant.Lease.ID, Token: grant.Token, TTL: 10 * time.Minute}); err != nil {
		t.Fatalf("renew: %v", err)
	}
	names := flatSegmentFiles(t, dir)
	if len(names) != 2 || names[0] != "@history-20261211-0001.jsonl" || names[1] != "@history-20261211-0002.jsonl" {
		t.Fatalf("segments after rotation = %v", names)
	}
	afterInfo, err := os.Stat(filepath.Join(dir, names[0]))
	if err != nil {
		t.Fatal(err)
	}
	afterBytes, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil {
		t.Fatal(err)
	}
	if beforeInfo.Sys().(*syscall.Stat_t).Ino != afterInfo.Sys().(*syscall.Stat_t).Ino {
		t.Fatal("rotation rewrote the old segment instead of leaving it append-only")
	}
	if string(beforeBytes) != string(afterBytes) {
		t.Fatal("old segment content changed during rotation")
	}
	if got := len(readFlatRows(t, dir, names[0])); got != 2 {
		t.Fatalf("first segment rows = %d, want 2", got)
	}
	if got := len(readFlatRows(t, dir, names[1])); got != 1 {
		t.Fatalf("second segment rows = %d, want 1", got)
	}
}

func TestFlatHistoryRotatesByBytesAndDay(t *testing.T) {
	dir := t.TempDir()
	h := newFlatHistory(dir, 500, 1000)
	day := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	row := []byte(`{"pad":"` + strings.Repeat("a", 180) + `"}`)
	for i := 0; i < 3; i++ {
		if err := h.Append(day.Add(time.Duration(i)*time.Minute), row); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	names := flatSegmentFiles(t, dir)
	if len(names) != 2 || names[0] != "@history-20261211-0001.jsonl" || names[1] != "@history-20261211-0002.jsonl" {
		t.Fatalf("byte rotation segments = %v", names)
	}
	// The next day starts at index 1 for that day.
	if err := h.Append(day.Add(24*time.Hour), row); err != nil {
		t.Fatalf("next-day append: %v", err)
	}
	names = flatSegmentFiles(t, dir)
	if len(names) != 3 || names[2] != "@history-20261212-0001.jsonl" {
		t.Fatalf("day rollover segments = %v", names)
	}
}

func TestFlatHistoryBoundedAppendNearLimit(t *testing.T) {
	dir := t.TempDir()
	day := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	const bigBytes = 4 << 20
	segName := flatHistorySegmentName(day, 1)
	segPath := filepath.Join(dir, segName)
	prefix := []byte(strings.Repeat("x", bigBytes) + "\n")
	if err := os.WriteFile(segPath, prefix, 0600); err != nil {
		t.Fatal(err)
	}
	meta := flatHistoryMeta{Segment: 1, Bytes: int64(len(prefix)), Rows: 1}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, flatHistoryMetaPrefix+day.Format(historyLayout)+flatHistoryMetaSuffix), append(metaBytes, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	infoBefore, err := os.Stat(segPath)
	if err != nil {
		t.Fatal(err)
	}
	rcharBefore := processRChar()
	h := newFlatHistory(dir, 8<<20, 10000)
	row := []byte(`{"seq":2}`)
	if err := h.Append(day, row); err != nil {
		t.Fatalf("append near large segment: %v", err)
	}
	rcharAfter := processRChar()
	if rcharAfter >= 0 && rcharBefore >= 0 && rcharAfter-rcharBefore > 64*1024 {
		t.Fatalf("append read %d bytes for a %d-byte segment; want bounded work", rcharAfter-rcharBefore, len(prefix))
	}
	infoAfter, err := os.Stat(segPath)
	if err != nil {
		t.Fatal(err)
	}
	if infoBefore.Sys().(*syscall.Stat_t).Ino != infoAfter.Sys().(*syscall.Stat_t).Ino {
		t.Fatal("append replaced the segment inode (rewrite instead of append)")
	}
	if infoAfter.Size() != infoBefore.Size()+int64(len(row))+1 {
		t.Fatalf("segment size = %d, want %d", infoAfter.Size(), infoBefore.Size()+int64(len(row))+1)
	}
	got, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got[:len(prefix)]) != string(prefix) {
		t.Fatal("existing segment prefix changed")
	}

	// A row that would exceed the byte limit rotates to a new segment without
	// reading or rewriting the old one.
	h2 := newFlatHistory(dir, infoAfter.Size()+2, 10000)
	oldBytes := got
	if err := h2.Append(day, []byte(`{"seq":3}`)); err != nil {
		t.Fatalf("rotating append: %v", err)
	}
	names := flatSegmentFiles(t, dir)
	if len(names) != 2 || names[0] != segName {
		t.Fatalf("segments after rotation = %v", names)
	}
	nowBytes, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(nowBytes) != string(oldBytes) {
		t.Fatal("rotating append modified the old segment")
	}
}

func TestFlatHistoryRecoversMissingState(t *testing.T) {
	dir := t.TempDir()
	day := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	h := newFlatHistory(dir, 0, 3)
	row := []byte(`{"seq":1}`)
	for i := 0; i < 3; i++ {
		if err := h.Append(day, row); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	statePath := filepath.Join(dir, flatHistoryMetaPrefix+day.Format(historyLayout)+flatHistoryMetaSuffix)
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := h.Append(day, row); err != nil {
		t.Fatalf("append after lost state: %v", err)
	}
	segments, err := h.ListSegments()
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 2 {
		t.Fatalf("segments after recovery = %+v, want 2", segments)
	}
	data1, err := os.ReadFile(filepath.Join(dir, segments[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	data2, err := os.ReadFile(filepath.Join(dir, segments[1].Name))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data1), "\n"); got != 3 {
		t.Fatalf("first segment rows = %d, want 3", got)
	}
	if got := strings.Count(string(data2), "\n"); got != 1 {
		t.Fatalf("second segment rows = %d, want 1", got)
	}
}

func TestFlatHistoryConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	day := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	const workers = 4
	const perWorker = 15
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			h := newFlatHistory(dir, 1<<20, 7)
			for i := 0; i < perWorker; i++ {
				row := []byte(fmt.Sprintf(`{"worker":%d,"i":%d}`, worker, i))
				if err := h.Append(day, row); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	segments, err := newFlatHistory(dir, 1<<20, 7).ListSegments()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, segment := range segments {
		data, err := os.ReadFile(filepath.Join(dir, segment.Name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) > 7 {
			t.Fatalf("%s has %d rows, want <= 7", segment.Name, len(lines))
		}
		for _, line := range lines {
			if seen[line] {
				t.Fatalf("duplicate row %s", line)
			}
			seen[line] = true
		}
	}
	if len(seen) != workers*perWorker {
		t.Fatalf("unique rows = %d, want %d", len(seen), workers*perWorker)
	}
}

func TestFlatHistoryReadsLegacyAndWritesFlat(t *testing.T) {
	legacy, fake, clock := testClient(t)
	mustInit(t, legacy)
	grant := acquire(t, legacy, "worker-1", "alpha")
	legacyNames, err := fake.List(leaseDir)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(legacyNames, "@history-20261211") {
		t.Fatalf("legacy history absent: %v", legacyNames)
	}
	legacyBefore, _, err := fake.ReadTable("_leases/@history-20261211")
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(t.TempDir(), "history")
	client := New(fake, Options{
		Now:        func() time.Time { return *clock },
		Process:    Process{Host: "alpha-host", PID: 4242, UID: 1000, GID: 1000, BootID: "boot-test"},
		MaxRetries: 5, RetryDelay: time.Millisecond,
		HistoryDir: dir,
	})
	*clock = clock.Add(2 * time.Minute)
	if _, err := client.Renew(context.Background(), RenewRequest{LeaseID: grant.Lease.ID, Token: grant.Token, TTL: 10 * time.Minute}); err != nil {
		t.Fatalf("flat renew: %v", err)
	}
	if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token}); err != nil {
		t.Fatalf("flat release: %v", err)
	}
	history, err := client.History(context.Background(), HistoryRequest{Day: *clock})
	if err != nil {
		t.Fatalf("combined history: %v", err)
	}
	ops := make([]string, 0, len(history))
	for _, row := range history {
		ops = append(ops, row.Op)
	}
	if got := strings.Join(ops, ","); got != "genesis,acquire,renew,release" {
		t.Fatalf("combined history ops = %q", got)
	}
	explanation, err := client.Explain(context.Background(), grant.Lease.ID)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	if len(explanation.Transitions) != 3 {
		t.Fatalf("explain transitions = %d, want 3", len(explanation.Transitions))
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if !report.OK {
		t.Fatalf("doctor findings = %v", report.Findings)
	}
	if len(report.History) != 2 {
		t.Fatalf("doctor history files = %+v, want legacy + flat", report.History)
	}
	legacyAfter, _, err := fake.ReadTable("_leases/@history-20261211")
	if err != nil {
		t.Fatal(err)
	}
	if string(legacyAfter) != string(legacyBefore) {
		t.Fatal("flat writes modified the legacy Sassaby history table")
	}
	names := flatSegmentFiles(t, dir)
	if len(names) != 1 {
		t.Fatalf("flat segments = %v", names)
	}
	if rows := readFlatRows(t, dir, names[0]); len(rows) != 2 || rows[0].Op != "renew" || rows[1].Op != "release" {
		t.Fatalf("flat rows = %+v", rows)
	}
}

func TestFlatHistoryFailureAndDoctorFix(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	badDir := filepath.Join(blocker, "history")
	client, _, clock := testFlatClient(t, badDir, 0, 0)
	var reported []error
	client.opts.OnHistoryError = func(err error) { reported = append(reported, err) }
	mustInit(t, client)
	grant := acquire(t, client, "worker-1", "alpha")
	if grant.HistoryError == "" {
		t.Fatal("failed flat history append was not reported")
	}
	if len(reported) == 0 {
		t.Fatal("OnHistoryError was not called")
	}
	// The state mutation succeeded despite the history failure.
	verified, err := client.Verify(context.Background(), VerifyRequest{LeaseID: grant.Lease.ID, Resources: []string{"alpha"}})
	if err != nil || !verified.Verified {
		t.Fatalf("verify after history failure = %+v, %v", verified, err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if len(report.Missing) == 0 {
		t.Fatal("doctor did not report missing rows after history failure")
	}
	fixed, err := client.Doctor(context.Background(), DoctorOptions{Fix: true})
	if err != nil {
		t.Fatalf("doctor fix: %v", err)
	}
	if !fixed.OK || fixed.Fixed == 0 {
		t.Fatalf("doctor fix = %+v", fixed)
	}
	history, err := client.History(context.Background(), HistoryRequest{Day: *clock})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history) != 2 || history[0].Op != "genesis" || history[1].Op != "acquire" {
		t.Fatalf("history after fix = %+v", history)
	}
}

func processRChar() int64 {
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "rchar:") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "rchar:"))
			n, err := strconv.ParseInt(value, 10, 64)
			if err == nil {
				return n
			}
		}
	}
	return -1
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
