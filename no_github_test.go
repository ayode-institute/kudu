// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoRemoteTrackerIntegration keeps Kudu a local lease store. Remote
// trackers, identities and hosted services belong to the applications that use
// it; a change that adds them here must fail this guard rather than quietly
// coupling the store to a service.
func TestNoRemoteTrackerIntegration(t *testing.T) {
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`api\.github\.com`),
		regexp.MustCompile(`exec\.Command(Context)?\([^)]*"gh"`),
		regexp.MustCompile(`\bGHAuthToken\b`),
		regexp.MustCompile(`\bGitHubUser\b`),
		regexp.MustCompile(`github_review_(post|confirm)`),
	}
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".artifacts", "bin", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		text := string(body)
		for _, pattern := range patterns {
			if pattern.MatchString(text) {
				t.Errorf("%s contains remote-tracker integration matching %s", path, pattern)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
