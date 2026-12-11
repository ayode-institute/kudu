// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

//go:build !linux

package kudu

import "fmt"

func newSassabyBackend(root string) (Backend, error) {
	return nil, fmt.Errorf("%w: %s (Kudu requires Linux)", ErrNotMounted, root)
}
