// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

package kudu

import "errors"

// ErrStale reports a compare-and-swap whose expected version no longer matches
// the live document.
var ErrStale = errors.New("kudu: state version is stale")

// Backend is the storage surface Kudu needs. The Sassaby implementation
// operates through a mounted filesystem; tests may supply an in-memory one.
//
// ReadTable returns a table's data without its trailing metadata record, plus
// the table's opaque content version. CAS replaces a table only when its
// current version equals expected; an empty expected means "create". AppendRow
// appends exactly one record through the store's append helper. List returns
// the names directly under dir.
type Backend interface {
	ReadTable(path string) (data []byte, version string, err error)
	CAS(path, expected string, data []byte) (version string, err error)
	Create(path string, data []byte) (version string, err error)
	AppendRow(path string, row []byte) error
	List(dir string) ([]string, error)
	Remove(path string) error
	Mkdir(path string) error
}
