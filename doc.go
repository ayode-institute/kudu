// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

// Package kudu provides durable, auditable claims over named resources: leases
// bounded by time, and locks bounded by their holder until released or broken
// by evidence.
//
// A Client keeps one live claim document and a daily append-only history in a
// mounted Sassaby filesystem. Acquisition is a compare-and-swap on the live
// document, so a claim that names several resources is granted all at once or
// not at all. Each transition records the caller's identity, the process that
// made the claim, the resources involved and the time of the commit.
package kudu
