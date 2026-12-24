// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultHistorySegmentMaxBytes int64 = 8 << 20
	defaultHistorySegmentMaxRows  int   = 10000
	flatHistoryExtension                = ".jsonl"
	flatHistoryLockName                 = ".history.lock"
	flatHistoryMetaPrefix               = ".history-"
	flatHistoryMetaSuffix               = ".state"
)

// flatHistory stores lease history as append-only JSONL segments in a plain
// directory outside the Sassaby mount. It never reads or rewrites an existing
// segment to append a row.
type flatHistory struct {
	dir      string
	maxBytes int64
	maxRows  int
	mu       sync.Mutex
}

type flatHistoryMeta struct {
	Segment int   `json:"segment"`
	Bytes   int64 `json:"bytes"`
	Rows    int   `json:"rows"`
}

type flatHistorySegment struct {
	Name  string
	Day   time.Time
	Index int
}

func newFlatHistory(dir string, maxBytes int64, maxRows int) *flatHistory {
	if maxBytes <= 0 {
		maxBytes = defaultHistorySegmentMaxBytes
	}
	if maxRows <= 0 {
		maxRows = defaultHistorySegmentMaxRows
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	return &flatHistory{dir: abs, maxBytes: maxBytes, maxRows: maxRows}
}

func flatHistorySegmentName(day time.Time, index int) string {
	return fmt.Sprintf("%s%s-%04d%s", historyPrefix, utcDay(day).Format(historyLayout), index, flatHistoryExtension)
}

func parseFlatHistorySegmentName(name string) (time.Time, int, bool) {
	if !strings.HasSuffix(name, flatHistoryExtension) {
		return time.Time{}, 0, false
	}
	base := strings.TrimSuffix(name, flatHistoryExtension)
	if !strings.HasPrefix(base, historyPrefix) {
		return time.Time{}, 0, false
	}
	rest := strings.TrimPrefix(base, historyPrefix)
	if len(rest) < len(historyLayout)+2 || rest[len(historyLayout)] != '-' {
		return time.Time{}, 0, false
	}
	day, err := time.Parse(historyLayout, rest[:len(historyLayout)])
	if err != nil {
		return time.Time{}, 0, false
	}
	indexText := rest[len(historyLayout)+1:]
	for _, c := range indexText {
		if c < '0' || c > '9' {
			return time.Time{}, 0, false
		}
	}
	index, err := strconv.Atoi(indexText)
	if err != nil || index < 1 {
		return time.Time{}, 0, false
	}
	return day.UTC(), index, true
}

func (h *flatHistory) lockPath() string {
	return filepath.Join(h.dir, flatHistoryLockName)
}

func (h *flatHistory) metaPath(day time.Time) string {
	return filepath.Join(h.dir, flatHistoryMetaPrefix+utcDay(day).Format(historyLayout)+flatHistoryMetaSuffix)
}

// withLock serializes access across processes through an flock on a dedicated
// lock file. Reads on a missing directory do not create anything.
func (h *flatHistory) withLock(exclusive, createDir bool, fn func() error) error {
	if createDir {
		if err := os.MkdirAll(h.dir, 0700); err != nil {
			return err
		}
	} else {
		if _, err := os.Stat(h.dir); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fn()
			}
			return err
		}
	}
	f, err := os.OpenFile(h.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func (h *flatHistory) readMeta(day time.Time) (flatHistoryMeta, bool, error) {
	data, err := os.ReadFile(h.metaPath(day))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return flatHistoryMeta{}, false, nil
		}
		return flatHistoryMeta{}, false, err
	}
	var meta flatHistoryMeta
	if err := json.Unmarshal(bytes.TrimSpace(data), &meta); err != nil {
		return flatHistoryMeta{}, false, nil
	}
	if meta.Segment < 1 || meta.Bytes < 0 || meta.Rows < 0 {
		return flatHistoryMeta{}, false, nil
	}
	return meta, true, nil
}

func (h *flatHistory) listDaySegmentsLocked(day time.Time) ([]flatHistorySegment, error) {
	entries, err := os.ReadDir(h.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	want := utcDay(day)
	out := make([]flatHistorySegment, 0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		segDay, index, ok := parseFlatHistorySegmentName(entry.Name())
		if !ok || !segDay.Equal(want) {
			continue
		}
		out = append(out, flatHistorySegment{Name: entry.Name(), Day: segDay, Index: index})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out, nil
}

// activeLocked returns the active segment's index, byte size and row count for
// one UTC day. The state file makes the common path O(1). If the state file is
// missing or stale, the next row starts a fresh segment after the highest
// existing segment for that day; an append never reads an existing segment.
func (h *flatHistory) activeLocked(day time.Time) (int, int64, int, error) {
	if meta, ok, err := h.readMeta(day); err != nil {
		return 0, 0, 0, err
	} else if ok {
		path := filepath.Join(h.dir, flatHistorySegmentName(day, meta.Segment))
		if info, statErr := os.Stat(path); statErr == nil && info.Mode().IsRegular() && info.Size() == meta.Bytes {
			return meta.Segment, meta.Bytes, meta.Rows, nil
		}
	}
	segments, err := h.listDaySegmentsLocked(day)
	if err != nil {
		return 0, 0, 0, err
	}
	if len(segments) == 0 {
		return 0, 0, 0, nil
	}
	return segments[len(segments)-1].Index + 1, 0, 0, nil
}

// Append writes exactly one JSONL row to the active segment for the UTC day,
// rotating first when the configured byte or row limit would be exceeded. It
// opens the segment with O_APPEND and never reads or rewrites an existing
// segment on the normal path.
func (h *flatHistory) Append(day time.Time, row []byte) error {
	if bytes.IndexByte(row, '\n') >= 0 {
		return errors.New("history row contains a newline")
	}
	day = utcDay(day)
	line := append(append([]byte(nil), row...), '\n')
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.withLock(true, true, func() error {
		index, size, rows, err := h.activeLocked(day)
		if err != nil {
			return err
		}
		if index == 0 {
			index = 1
		} else if (h.maxBytes > 0 && size > 0 && size+int64(len(line)) > h.maxBytes) ||
			(h.maxRows > 0 && rows >= h.maxRows) {
			index++
			size = 0
			rows = 0
		}
		name := flatHistorySegmentName(day, index)
		path := filepath.Join(h.dir, name)
		_, statErr := os.Stat(path)
		newSegment := errors.Is(statErr, fs.ErrNotExist)
		originalSize := size
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			return err
		}
		written, writeErr := f.Write(line)
		if writeErr == nil && written != len(line) {
			writeErr = io.ErrShortWrite
		}
		if writeErr != nil {
			_ = f.Truncate(originalSize)
			_ = f.Close()
			return writeErr
		}
		if syncErr := f.Sync(); syncErr != nil {
			_ = f.Truncate(originalSize)
			_ = f.Close()
			return syncErr
		}
		if closeErr := f.Close(); closeErr != nil {
			return closeErr
		}
		if newSegment {
			if err := syncHistoryDir(h.dir); err != nil {
				return err
			}
		}
		meta := flatHistoryMeta{Segment: index, Bytes: size + int64(len(line)), Rows: rows + 1}
		encoded, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		return os.WriteFile(h.metaPath(day), append(encoded, '\n'), 0600)
	})
}

func syncHistoryDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// ListSegments returns every flat history segment under the directory, sorted
// by UTC day and segment index.
func (h *flatHistory) ListSegments() ([]flatHistorySegment, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]flatHistorySegment, 0)
	err := h.withLock(false, false, func() error {
		entries, readErr := os.ReadDir(h.dir)
		if readErr != nil {
			if errors.Is(readErr, fs.ErrNotExist) {
				return nil
			}
			return readErr
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			day, index, ok := parseFlatHistorySegmentName(entry.Name())
			if !ok {
				continue
			}
			out = append(out, flatHistorySegment{Name: entry.Name(), Day: day, Index: index})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Day.Equal(out[j].Day) {
			return out[i].Day.Before(out[j].Day)
		}
		return out[i].Index < out[j].Index
	})
	return out, nil
}

// ReadSegment reads one flat history segment. Only names accepted by
// parseFlatHistorySegmentName are opened.
func (h *flatHistory) ReadSegment(name string) ([]byte, error) {
	if _, _, ok := parseFlatHistorySegmentName(name); !ok {
		return nil, fmt.Errorf("invalid flat history segment %q", name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var data []byte
	err := h.withLock(false, false, func() error {
		var readErr error
		data, readErr = os.ReadFile(filepath.Join(h.dir, name))
		if readErr != nil {
			if errors.Is(readErr, fs.ErrNotExist) {
				return fmt.Errorf("%w: flat history segment %s", ErrHistory, name)
			}
			return readErr
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}
