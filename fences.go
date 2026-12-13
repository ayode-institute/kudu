// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"encoding/json"
	"sort"
)

// resourceMap is a per-resource map serialized as an ARRAY of
// {resource, value} entries. The resource is a VALUE, not a JSON object key:
// Sassaby reserves '/' in keys, and a stack resource is
// "stack:<silo>/<stack>/<colour>". Keeping the resource in a value accepts any
// key and keeps the document readable.
type resourceMap[T any] map[string]T

type resourceEntry[T any] struct {
	Resource string `json:"resource"`
	Value    T      `json:"value"`
}

// MarshalJSON writes one entry per resource, sorted by resource so the
// document's content hash does not depend on map iteration order.
func (m resourceMap[T]) MarshalJSON() ([]byte, error) {
	entries := make([]resourceEntry[T], 0, len(m))
	for resource, value := range m {
		entries = append(entries, resourceEntry[T]{Resource: resource, Value: value})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Resource < entries[j].Resource })
	return json.Marshal(entries)
}

// UnmarshalJSON reads the entry array. There is no legacy object form: the
// store is re-initialized when the representation changes, and an object here
// is a corrupt document, not a migration to support.
func (m *resourceMap[T]) UnmarshalJSON(data []byte) error {
	var entries []resourceEntry[T]
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	out := make(resourceMap[T], len(entries))
	for _, entry := range entries {
		out[entry.Resource] = entry.Value
	}
	*m = out
	return nil
}

// Fences is the per-resource fence counter of the live document and of one
// transition.
type Fences = resourceMap[uint64]

// Capacity is the per-resource capacity of the policy.
type Capacity = resourceMap[int]
