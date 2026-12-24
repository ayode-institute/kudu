// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestHelpVersionAndLicense(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("--help exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "acquire") {
		t.Fatalf("--help output does not list acquire: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "expand") {
		t.Fatalf("--help output does not list expand: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "break") {
		t.Fatalf("--help output does not list break: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "--history-dir") {
		t.Fatalf("--help output does not mention --history-dir: %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("--version exited %d: %s", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) == "" {
		t.Fatal("--version printed nothing")
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--license"}, &stdout, &stderr); code != 0 {
		t.Fatalf("--license exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "MIT License") {
		t.Fatal("--license did not print the MIT license")
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"unknown-command"}, &stdout, &stderr); code != 2 {
		t.Fatalf("unknown command exited %d, want 2", code)
	}
}
