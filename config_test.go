// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultConfigPathHonorsXDGConfigHome(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	path, err := defaultConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, "kudu", "config.json"); path != want {
		t.Fatalf("defaultConfigPath = %q, want %q", path, want)
	}
}

func TestDefaultConfigPathFallsBackToHomeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", home)
	path, err := defaultConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".config", "kudu", "config.json"); path != want {
		t.Fatalf("defaultConfigPath = %q, want %q", path, want)
	}
}

func TestResolveRecentLimitReadsStandardKuduConfig(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	directory := filepath.Join(base, "kudu")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "config.json"), []byte(`{"recentLimit":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveRecentLimit(Options{})
	if err != nil || got != 7 {
		t.Fatalf("resolveRecentLimit = %d, %v; want 7", got, err)
	}
}

func TestResolveRecentLimitDefaultsAndOverrides(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	got, err := resolveRecentLimit(Options{ConfigPath: missing})
	if err != nil || got != DefaultRecentLimit {
		t.Fatalf("missing config = %d, %v; want default %d", got, err, DefaultRecentLimit)
	}
	emptyObject := writeConfig(t, `{}`)
	if got, err := resolveRecentLimit(Options{ConfigPath: emptyObject}); err != nil || got != DefaultRecentLimit {
		t.Fatalf("empty object config = %d, %v; want default %d", got, err, DefaultRecentLimit)
	}
	configured := writeConfig(t, `{"recentLimit": 7}`)
	if got, err := resolveRecentLimit(Options{ConfigPath: configured}); err != nil || got != 7 {
		t.Fatalf("configured limit = %d, %v; want 7", got, err)
	}
	if got, err := resolveRecentLimit(Options{ConfigPath: configured, RecentLimit: 5}); err != nil || got != 5 {
		t.Fatalf("explicit override = %d, %v; want 5", got, err)
	}
	// A malformed config is still refused when an explicit option is also set;
	// the explicit value only resolves the precedence once config is valid.
	bad := writeConfig(t, `{`)
	if _, err := resolveRecentLimit(Options{ConfigPath: bad, RecentLimit: 9}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("explicit over malformed config = %v, want ErrInvalidRequest", err)
	}
	for _, limit := range []int{MinRecentLimit, MaxRecentLimit} {
		path := writeConfig(t, `{"recentLimit": `+strings.TrimSpace(jsonNumber(limit))+`}`)
		if got, err := resolveRecentLimit(Options{ConfigPath: path}); err != nil || got != limit {
			t.Fatalf("bound config %d = %d, %v", limit, got, err)
		}
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"zero", `{"recentLimit": 0}`},
		{"negative", `{"recentLimit": -1}`},
		{"above max", `{"recentLimit": 1025}`},
		{"malformed", `{`},
		{"empty file", ""},
		{"unknown field", `{"recentLimit": 7, "other": true}`},
		{"trailing content", `{"recentLimit": 7} {}`},
	} {
		path := writeConfig(t, tc.body)
		if _, err := resolveRecentLimit(Options{ConfigPath: path}); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s config = %v, want ErrInvalidRequest", tc.name, err)
		}
	}
	for _, limit := range []int{-1, MaxRecentLimit + 1} {
		if _, err := resolveRecentLimit(Options{ConfigPath: missing, RecentLimit: limit}); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("explicit limit %d = %v, want ErrInvalidRequest", limit, err)
		}
	}
}

func jsonNumber(value int) string {
	b, _ := json.Marshal(value)
	return string(b)
}

func TestOpenSassabyRejectsMalformedConfig(t *testing.T) {
	for _, body := range []string{`{`, `{"recentLimit": 0}`, `{"recentLimit": 1025}`} {
		path := writeConfig(t, body)
		_, err := OpenSassaby(filepath.Join(t.TempDir(), "not-a-mount"), Options{ConfigPath: path})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("OpenSassaby with %q = %v, want ErrInvalidRequest", body, err)
		}
		if !strings.Contains(err.Error(), "config") && !strings.Contains(err.Error(), "recentLimit") {
			t.Fatalf("error %q does not name the config problem", err)
		}
	}
}

func TestNewDefersConfigErrorToOperations(t *testing.T) {
	path := writeConfig(t, `{"recentLimit": 99999}`)
	client := New(newFakeBackend(), Options{ConfigPath: path, Process: testProcess()})
	if _, err := client.Init(context.Background()); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Init with bad config = %v, want ErrInvalidRequest", err)
	}
	if _, err := client.Status(context.Background(), StatusRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Status with bad config = %v, want ErrInvalidRequest", err)
	}
}

func newConfigTestClient(t *testing.T, path string, opts Options) (*Client, *fakeBackend, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	clock := &now
	fake := newFakeBackend()
	opts.Now = func() time.Time { return *clock }
	opts.Process = testProcess()
	opts.ConfigPath = path
	if opts.MaxRetries == 0 {
		opts.MaxRetries = 5
	}
	if opts.RetryDelay == 0 {
		opts.RetryDelay = time.Millisecond
	}
	return New(fake, opts), fake, clock
}

func churnTransitions(t *testing.T, client *Client, rounds int) {
	t.Helper()
	for i := 0; i < rounds; i++ {
		grant := acquire(t, client, "worker", "alpha")
		if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token}); err != nil {
			t.Fatalf("release: %v", err)
		}
	}
}

func TestRecentLimitConfigShrinksStateWindow(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	client, _, _ := newConfigTestClient(t, missing, Options{})
	mustInit(t, client)
	churnTransitions(t, client, 20) // genesis + 40 transitions > 32
	status, err := client.Status(context.Background(), StatusRequest{IncludeRecent: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Recent) != DefaultRecentLimit {
		t.Fatalf("default recent rows = %d, want %d", len(status.Recent), DefaultRecentLimit)
	}
	if status.Recent[len(status.Recent)-1].Seq != status.Seq {
		t.Fatalf("last recent seq = %d, state seq = %d", status.Recent[len(status.Recent)-1].Seq, status.Seq)
	}

	configured := writeConfig(t, `{"recentLimit": 7}`)
	client7, _, _ := newConfigTestClient(t, configured, Options{})
	mustInit(t, client7)
	churnTransitions(t, client7, 10)
	status7, err := client7.Status(context.Background(), StatusRequest{IncludeRecent: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status7.Recent) != 7 {
		t.Fatalf("configured recent rows = %d, want 7", len(status7.Recent))
	}

	client5, _, _ := newConfigTestClient(t, configured, Options{RecentLimit: 5})
	mustInit(t, client5)
	churnTransitions(t, client5, 10)
	status5, err := client5.Status(context.Background(), StatusRequest{IncludeRecent: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status5.Recent) != 5 {
		t.Fatalf("explicit override recent rows = %d, want 5", len(status5.Recent))
	}
}

func TestRecentLimitOneKeepsReconciliationAnchor(t *testing.T) {
	configured := writeConfig(t, `{"recentLimit": 1}`)
	client, _, _ := newConfigTestClient(t, configured, Options{})
	mustInit(t, client)
	grant := acquire(t, client, "worker", "alpha")
	// Release adds the next transition and still keeps only the newest row.
	if _, err := client.Release(context.Background(), ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token}); err != nil {
		t.Fatal(err)
	}
	status, err := client.Status(context.Background(), StatusRequest{IncludeRecent: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Recent) != 1 || status.Recent[0].Op != "release" || status.Recent[0].Seq != status.Seq {
		t.Fatalf("recent = %+v, state seq %d", status.Recent, status.Seq)
	}
	report, err := client.Doctor(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK {
		t.Fatalf("doctor found %v", report.Findings)
	}
}

func TestLegacyStateLoadsAndTrimsOnNextWrite(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	legacyWriter, fake, clock := newConfigTestClient(t, missing, Options{RecentLimit: 256})
	mustInit(t, legacyWriter)
	churnTransitions(t, legacyWriter, 128) // genesis + 256 transitions -> 256 retained
	status, err := legacyWriter.Status(context.Background(), StatusRequest{IncludeRecent: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Recent) != 256 {
		t.Fatalf("seed recent rows = %d, want 256", len(status.Recent))
	}
	// Rewrite the state as a legacy v1 document without the waiters field.
	data, version, err := fake.ReadTable(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["format"] = legacyStateFormat
	delete(raw, "waiters")
	legacyData, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fake.CAS(statePath, version, append(legacyData, '\n')); err != nil {
		t.Fatal(err)
	}

	reader := New(fake, Options{
		Now:        func() time.Time { return *clock },
		Process:    testProcess(),
		ConfigPath: missing,
		MaxRetries: 5,
		RetryDelay: time.Millisecond,
	}) // default recent limit 32
	loaded, err := reader.Status(context.Background(), StatusRequest{IncludeRecent: true})
	if err != nil {
		t.Fatalf("load legacy state: %v", err)
	}
	if loaded.Format != legacyStateFormat {
		t.Fatalf("loaded format = %q, want legacy", loaded.Format)
	}
	if len(loaded.Recent) != 256 {
		t.Fatalf("loaded recent rows = %d, want 256 before write", len(loaded.Recent))
	}

	grant, err := reader.Acquire(context.Background(), AcquireRequest{
		Resources: []string{"alpha"},
		TTL:       10 * time.Minute,
		Holder:    HolderInput{Producer: "new-writer"},
	})
	if err != nil {
		t.Fatalf("acquire over legacy state: %v", err)
	}
	_ = grant
	trimmed, err := reader.Status(context.Background(), StatusRequest{IncludeRecent: true})
	if err != nil {
		t.Fatal(err)
	}
	if trimmed.Format != StateFormat {
		t.Fatalf("upgraded format = %q, want %q", trimmed.Format, StateFormat)
	}
	if len(trimmed.Recent) != DefaultRecentLimit {
		t.Fatalf("trimmed recent rows = %d, want %d", len(trimmed.Recent), DefaultRecentLimit)
	}
	if trimmed.Recent[len(trimmed.Recent)-1].Seq != trimmed.Seq {
		t.Fatalf("last recent seq = %d, state seq = %d", trimmed.Recent[len(trimmed.Recent)-1].Seq, trimmed.Seq)
	}
	rawData, _, err := fake.ReadTable(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(rawData, &stored); err != nil {
		t.Fatal(err)
	}
	if _, ok := stored["waiters"]; !ok {
		t.Fatal("v2 state document has no waiters field")
	}
}
