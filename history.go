// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"time"
)

const (
	historyPrefix  = "@history-"
	historyLayout  = "20060102"
	dayLayout      = "2006-01-02"
	maxHistoryDays = 3660
)

type historyEntry struct {
	Name    string
	Day     time.Time
	Segment int
	Legacy  bool
}

func utcDay(t time.Time) time.Time {
	year, month, day := t.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func historyName(t time.Time) string {
	return historyPrefix + utcDay(t).Format(historyLayout)
}

func parseHistoryName(name string) (time.Time, bool) {
	if len(name) != len(historyPrefix)+8 || name[:len(historyPrefix)] != historyPrefix {
		return time.Time{}, false
	}
	day, err := time.Parse(historyLayout, name[len(historyPrefix):])
	if err != nil {
		return time.Time{}, false
	}
	return day.UTC(), true
}

func (c *Client) appendHistoryRow(row Transition) error {
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	if c.history != nil {
		return c.history.Append(row.TS, data)
	}
	return c.backend.AppendRow(path.Join(leaseDir, historyName(row.TS)), data)
}

func (c *Client) appendTransitions(rows []Transition) error {
	for _, row := range rows {
		if err := c.appendHistoryRow(row); err != nil {
			return fmt.Errorf("%w: seq %d: %v", ErrHistory, row.Seq, err)
		}
	}
	return nil
}

func (c *Client) listHistory() ([]historyEntry, error) {
	names, err := c.backend.List(leaseDir)
	if err != nil {
		return nil, err
	}
	entries := make([]historyEntry, 0, len(names))
	for _, name := range names {
		day, ok := parseHistoryName(name)
		if !ok {
			continue
		}
		entries = append(entries, historyEntry{Name: name, Day: day, Legacy: true})
	}
	if c.history != nil {
		segments, err := c.history.ListSegments()
		if err != nil {
			return nil, err
		}
		for _, segment := range segments {
			entries = append(entries, historyEntry{
				Name: segment.Name, Day: segment.Day, Segment: segment.Index,
			})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].Day.Equal(entries[j].Day) {
			return entries[i].Day.Before(entries[j].Day)
		}
		if entries[i].Legacy != entries[j].Legacy {
			return entries[i].Legacy
		}
		if entries[i].Segment != entries[j].Segment {
			return entries[i].Segment < entries[j].Segment
		}
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

func decodeHistory(data []byte) ([]Transition, error) {
	var rows []Transition
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || bytes.HasPrefix(line, []byte(`{"_metadata"`)) {
			continue
		}
		var row Transition
		if err := json.Unmarshal(line, &row); err != nil {
			return nil, err
		}
		if row.Format != HistoryFormat {
			return nil, fmt.Errorf("row format %q", row.Format)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (c *Client) readHistoryFile(entry historyEntry) ([]Transition, string, error) {
	var data []byte
	var version string
	var err error
	if entry.Legacy {
		data, version, err = c.backend.ReadTable(path.Join(leaseDir, entry.Name))
	} else if c.history != nil {
		data, err = c.history.ReadSegment(entry.Name)
	} else {
		return nil, "", fmt.Errorf("%w: %s: flat history is not configured", ErrHistory, entry.Name)
	}
	if err != nil {
		return nil, "", err
	}
	rows, err := decodeHistory(data)
	if err != nil {
		return nil, version, fmt.Errorf("%w: %s: %v", ErrHistory, entry.Name, err)
	}
	return rows, version, nil
}

func historyDays(from, to time.Time) ([]time.Time, error) {
	from, to = utcDay(from), utcDay(to)
	if to.Before(from) {
		return nil, fmt.Errorf("%w: history range ends before it starts", ErrInvalidRequest)
	}
	days := []time.Time{}
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		if len(days) >= maxHistoryDays {
			return nil, fmt.Errorf("%w: history range exceeds %d days", ErrInvalidRequest, maxHistoryDays)
		}
		days = append(days, day)
	}
	return days, nil
}

func (c *Client) readHistoryRange(from, to time.Time) ([]Transition, []HistoryFile, []string, error) {
	entries, err := c.listHistory()
	if err != nil {
		return nil, nil, nil, err
	}
	from, to = utcDay(from), utcDay(to)
	var rows []Transition
	var files []HistoryFile
	var findings []string
	for _, entry := range entries {
		if entry.Day.Before(from) || entry.Day.After(to) {
			continue
		}
		dayRows, version, err := c.readHistoryFile(entry)
		if err != nil {
			findings = append(findings, err.Error())
			continue
		}
		file := HistoryFile{
			Day:     entry.Day.Format(dayLayout),
			File:    entry.Name,
			Rows:    len(dayRows),
			Version: version,
		}
		if len(dayRows) > 0 {
			file.FirstSeq = dayRows[0].Seq
			file.LastSeq = dayRows[len(dayRows)-1].Seq
		}
		files = append(files, file)
		rows = append(rows, dayRows...)
	}
	return rows, files, findings, nil
}

func (c *Client) readAllHistory() ([]Transition, []HistoryFile, []string, error) {
	entries, err := c.listHistory()
	if err != nil {
		return nil, nil, nil, err
	}
	var rows []Transition
	var files []HistoryFile
	var findings []string
	for _, entry := range entries {
		dayRows, version, err := c.readHistoryFile(entry)
		if err != nil {
			findings = append(findings, err.Error())
			continue
		}
		file := HistoryFile{
			Day:     entry.Day.Format(dayLayout),
			File:    entry.Name,
			Rows:    len(dayRows),
			Version: version,
		}
		if len(dayRows) > 0 {
			file.FirstSeq = dayRows[0].Seq
			file.LastSeq = dayRows[len(dayRows)-1].Seq
		}
		files = append(files, file)
		rows = append(rows, dayRows...)
	}
	return rows, files, findings, nil
}

func mergeTransitions(a, b []Transition) []Transition {
	bySeq := make(map[uint64]Transition, len(a)+len(b))
	add := func(rows []Transition) {
		for _, row := range rows {
			if existing, ok := bySeq[row.Seq]; ok {
				if existing.StateRef.ToVersion == "" && row.StateRef.ToVersion != "" {
					bySeq[row.Seq] = row
				}
				continue
			}
			bySeq[row.Seq] = row
		}
	}
	add(a)
	add(b)
	out := make([]Transition, 0, len(bySeq))
	for _, row := range bySeq {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

func transitionHolds(row Transition, resource string) bool {
	for _, name := range row.Resources {
		if name == resource {
			return true
		}
	}
	for _, name := range row.Remaining {
		if name == resource {
			return true
		}
	}
	return false
}
