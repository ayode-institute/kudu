// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// NormalizeResources validates a requested resource set and returns it in
// canonical order. Names are opaque, case-sensitive strings; duplicates are
// collapsed, and empty, oversized, invalid-UTF-8 and control-bearing names are
// refused.
func NormalizeResources(resources []string) ([]string, error) {
	if len(resources) == 0 {
		return nil, fmt.Errorf("%w: at least one resource is required", ErrInvalidRequest)
	}
	if len(resources) > MaxResources {
		return nil, fmt.Errorf("%w: at most %d resources are allowed", ErrInvalidRequest, MaxResources)
	}
	seen := make(map[string]bool, len(resources))
	out := make([]string, 0, len(resources))
	for _, raw := range resources {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, fmt.Errorf("%w: resource names must not be empty", ErrInvalidResource)
		}
		if len(name) > MaxResourceBytes {
			return nil, fmt.Errorf("%w: resource name exceeds %d bytes", ErrInvalidResource, MaxResourceBytes)
		}
		if !utf8.ValidString(name) {
			return nil, fmt.Errorf("%w: resource name is not valid UTF-8", ErrInvalidResource)
		}
		for _, r := range name {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("%w: resource name contains a control character", ErrInvalidResource)
			}
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func resourceNames(grants []ResourceGrant) []string {
	out := make([]string, 0, len(grants))
	for _, grant := range grants {
		out = append(out, grant.Resource)
	}
	return out
}

func hasResource(grants []ResourceGrant, resource string) bool {
	for _, grant := range grants {
		if grant.Resource == resource {
			return true
		}
	}
	return false
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func normalizeLabels(labels map[string]string) (map[string]string, error) {
	if len(labels) == 0 {
		return nil, nil
	}
	total := 0
	out := make(map[string]string, len(labels))
	for key, value := range labels {
		if key == "" {
			return nil, fmt.Errorf("%w: label names must not be empty", ErrInvalidRequest)
		}
		if !utf8.ValidString(key) || !utf8.ValidString(value) {
			return nil, fmt.Errorf("%w: label %q is not valid UTF-8", ErrInvalidRequest, key)
		}
		for _, r := range key {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("%w: label name %q contains a control character", ErrInvalidRequest, key)
			}
		}
		total += len(key) + len(value)
		out[key] = value
	}
	if total > MaxLabelsBytes {
		return nil, fmt.Errorf("%w: labels exceed %d bytes", ErrInvalidRequest, MaxLabelsBytes)
	}
	return out, nil
}
