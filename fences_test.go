// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import (
	"encoding/json"
	"strings"
	"testing"
)

// A stack resource contains '/', which Sassaby reserves in a JSON object key.
// The fence must therefore be an entry whose resource is a value.
func TestFencesMarshalUsesAValueForAResourceWithSlash(t *testing.T) {
	resource := "stack:development/supervisor-roles/blue"
	data, err := json.Marshal(Fences{"build:global": 1, resource: 2})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"`+resource+`":`) {
		t.Fatalf("the resource is still a key: %s", data)
	}
	if !strings.Contains(string(data), `"resource":"`+resource+`"`) {
		t.Fatalf("the resource is not a value: %s", data)
	}
	var round Fences
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	if round[resource] != 2 || round["build:global"] != 1 {
		t.Fatalf("round trip = %+v", round)
	}
}

// The same representation is used by a transition's fence and the policy's
// per-resource capacity; a stack capacity must not become an object key either.
func TestCapacityUsesTheEntryArray(t *testing.T) {
	resource := "stack:development/supervisor-roles/blue"
	data, err := json.Marshal(Capacity{resource: 4})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"`+resource+`":`) {
		t.Fatalf("the capacity resource is still a key: %s", data)
	}
	var round Capacity
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	if round[resource] != 4 {
		t.Fatalf("capacity round trip = %+v", round)
	}
}
