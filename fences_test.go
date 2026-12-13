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

// A store written before the change keyed the object by the resource; it must
// still decode without a migration.
func TestFencesDecodeTheLegacyObject(t *testing.T) {
	var f Fences
	if err := json.Unmarshal([]byte(`{"build:global":3}`), &f); err != nil {
		t.Fatal(err)
	}
	if f["build:global"] != 3 {
		t.Fatalf("legacy decode = %+v", f)
	}
}
