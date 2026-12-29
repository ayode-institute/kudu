// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// currentProcess reads the calling process's identity. Every field is
// best-effort: an unreadable procfs leaves the corresponding field empty
// rather than failing the claim.
func currentProcess() Process {
	return processIdentity("/proc")
}

func processIdentity(procRoot string) Process {
	p := Process{
		PID:  os.Getpid(),
		PPID: os.Getppid(),
		UID:  uint32(os.Getuid()),
		GID:  uint32(os.Getgid()),
	}
	if host, err := os.Hostname(); err == nil {
		p.Host = host
	}
	if b, err := os.ReadFile(filepath.Join(procRoot, "sys/kernel/random/boot_id")); err == nil {
		p.BootID = strings.TrimSpace(string(b))
	}
	if ticks, err := startTicks(filepath.Join(procRoot, "self/stat")); err == nil {
		p.StartTicks = ticks
	}
	if exe, err := os.Executable(); err == nil {
		p.Executable = exe
	}
	return p
}

// startTicks returns field 22 of a Linux stat line: the process start time in
// clock ticks since boot. The comm field may contain spaces and parentheses,
// so parsing starts after the last ')'.
func startTicks(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	s := string(b)
	end := strings.LastIndexByte(s, ')')
	if end < 0 || end+1 >= len(s) {
		return 0, fmt.Errorf("stat: missing command terminator")
	}
	fields := strings.Fields(s[end+1:])
	// The first field after ')' is field 3 (state); starttime is field 22.
	const startTimeIndex = 19
	if len(fields) <= startTimeIndex {
		return 0, fmt.Errorf("stat: only %d fields after command", len(fields))
	}
	ticks, err := strconv.ParseUint(fields[startTimeIndex], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("stat: starttime: %w", err)
	}
	return ticks, nil
}

func validProcess(p Process) error {
	if strings.TrimSpace(p.Host) == "" {
		return fmt.Errorf("%w: process host is required", ErrInvalidRequest)
	}
	if p.PID <= 0 {
		return fmt.Errorf("%w: process pid must be positive", ErrInvalidRequest)
	}
	return nil
}

// processDeathReason returns the verified proof that an observed process is
// gone from this host, or the empty string when Kudu cannot prove it. A
// different host is unverifiable and left to expiry or explicit cancellation;
// a changed boot on the same host proves every process from the old boot gone;
// on the same boot an absent PID or a different start-time value (PID reuse)
// proves the original requester gone. Missing legacy fields are never guessed.
func processDeathReason(holder, self Process) string {
	if holder.Host == "" || self.Host == "" || holder.Host != self.Host {
		return ""
	}
	if holder.BootID == "" || self.BootID == "" {
		return ""
	}
	if holder.BootID != self.BootID {
		return EvidenceBootChanged
	}
	if holder.PID <= 0 || holder.StartTicks == 0 {
		return ""
	}
	proc := filepath.Join("/proc", strconv.Itoa(holder.PID))
	if _, err := os.Stat(proc); err != nil {
		if os.IsNotExist(err) {
			return EvidenceProcessGone
		}
		return ""
	}
	ticks, err := startTicks(filepath.Join(proc, "stat"))
	if err != nil {
		if os.IsNotExist(err) {
			return EvidenceProcessGone
		}
		return ""
	}
	if ticks != holder.StartTicks {
		return EvidenceProcessGone
	}
	return ""
}

// verifyEvidence checks the proof Kudu can check itself. Only same-host
// evidence is verifiable: a different host is an attestation, recorded and not
// rejected. A live holder with a reused PID is not gone; a different boot is.
func verifyEvidence(kind string, holder, self Process) bool {
	switch kind {
	case EvidenceBootChanged, EvidenceProcessGone:
		return processDeathReason(holder, self) == kind
	}
	return false
}
