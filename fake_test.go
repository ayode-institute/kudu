// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"
	"time"
)

type fakeTable struct {
	data    []byte
	version string
	writes  int
}

type fakeBackend struct {
	mu         sync.Mutex
	tables     map[string]*fakeTable
	dirs       map[string]bool
	failAppend error
	casDelay   time.Duration
	staleCAS   int
	casErr     error
	casCalls   int
}

// testProcess is a deterministic host/boot identity whose pid and start ticks
// belong to the running test process, so lazy dead-process checks keep test
// leases alive while they are expected to hold.
func testProcess() Process {
	p := currentProcess()
	p.Host = "alpha-host"
	p.BootID = "boot-test"
	p.UID = 1000
	p.GID = 1000
	return p
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{tables: map[string]*fakeTable{}, dirs: map[string]bool{}}
}

func (f *fakeBackend) ReadTable(path string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	table, ok := f.tables[path]
	if !ok {
		return nil, "", ErrNotFound
	}
	return append([]byte(nil), table.data...), table.version, nil
}

func (f *fakeBackend) CAS(path, expected string, data []byte) (string, error) {
	if f.casDelay > 0 {
		time.Sleep(f.casDelay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.casCalls++
	if f.casErr != nil {
		return "", f.casErr
	}
	if f.staleCAS > 0 {
		f.staleCAS--
		return "", ErrStale
	}
	table, ok := f.tables[path]
	if expected == "" {
		if ok {
			return "", ErrStale
		}
		table = &fakeTable{}
		f.tables[path] = table
	} else if !ok || table.version != expected {
		return "", ErrStale
	}
	table.writes++
	table.data = append([]byte(nil), data...)
	table.version = fmt.Sprintf("v%d", table.writes)
	return table.version, nil
}

func (f *fakeBackend) Create(path string, data []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tables[path]; ok {
		return "", fmt.Errorf("%w: exists", ErrAlreadyInitialized)
	}
	table := &fakeTable{data: append([]byte(nil), data...), version: "v1", writes: 1}
	f.tables[path] = table
	return table.version, nil
}

func (f *fakeBackend) AppendRow(path string, row []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAppend != nil {
		return f.failAppend
	}
	table, ok := f.tables[path]
	if !ok {
		table = &fakeTable{}
		f.tables[path] = table
	}
	table.data = append(table.data, row...)
	table.data = append(table.data, '\n')
	table.writes++
	table.version = fmt.Sprintf("v%d", table.writes)
	return nil
}

func (f *fakeBackend) List(dir string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := strings.TrimSuffix(dir, "/") + "/"
	names := make([]string, 0)
	for name := range f.tables {
		if strings.HasPrefix(name, prefix) {
			rest := strings.TrimPrefix(name, prefix)
			if !strings.Contains(rest, "/") {
				names = append(names, rest)
			}
		}
	}
	sort.Strings(names)
	return names, nil
}

func (f *fakeBackend) Remove(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tables[path]; !ok {
		return ErrNotFound
	}
	delete(f.tables, path)
	return nil
}

func (f *fakeBackend) Mkdir(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dirs[path] {
		return fs.ErrExist
	}
	f.dirs[path] = true
	return nil
}
