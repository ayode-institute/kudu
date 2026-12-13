// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"bytes"
	"encoding/json"
	"sort"
)

// Fences is the per-resource fence counter in the live document. It is a map in
// memory and an ARRAY on disk: the resource is a VALUE, not a JSON object key.
// Sassaby reserves '/' in keys and a stack resource is
// "stack:<silo>/<stack>/<colour>", so a keyed object is refused by the store
// (EINVAL: reserved key). The array form accepts any resource and keeps the
// document readable. The legacy object form is still decoded.
type Fences map[string]uint64

type fenceEntry struct {
	Resource string `json:"resource"`
	Fence    uint64 `json:"fence"`
}

// MarshalJSON writes one entry per resource, sorted by resource so the
// document's content hash does not depend on map iteration order.
func (f Fences) MarshalJSON() ([]byte, error) {
	entries := make([]fenceEntry, 0, len(f))
	for resource, fence := range f {
		entries = append(entries, fenceEntry{Resource: resource, Fence: fence})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Resource < entries[j].Resource })
	return json.Marshal(entries)
}

// UnmarshalJSON accepts the array form and the legacy keyed object, so a store
// written before this change is read without migration.
func (f *Fences) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var entries []fenceEntry
		if err := json.Unmarshal(data, &entries); err != nil {
			return err
		}
		out := make(Fences, len(entries))
		for _, entry := range entries {
			out[entry.Resource] = entry.Fence
		}
		*f = out
		return nil
	}
	var legacy map[string]uint64
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	out := make(Fences, len(legacy))
	for resource, fence := range legacy {
		out[resource] = fence
	}
	*f = out
	return nil
}
