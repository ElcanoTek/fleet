// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

// Package fleet is the module root. It exists for one reason: go:embed cannot
// reach a parent directory, and the operator files a box needs live in several
// top-level trees (scripts/, deploy/, config/default). internal/deployfiles is
// the only importer; it extracts them (ADR-0132).
package fleet

import "embed"

// OperatorFiles are the operator scripts, systemd units and generic client
// bundle a production box runs, at the paths they have in this repository, so
// a script resolves its siblings the same way from a checkout and from an
// extracted tree. The patterns name what a box uses, not whole directories:
// CI and development scripts stay out of the binary.
//
// internal/deployfiles/deployfiles_test.go fails when an embedded script
// sources or calls a file that is not listed here.
//
//go:embed scripts/bootstrap.sh scripts/build-sandbox-image.sh scripts/doctor.sh scripts/update.sh scripts/version.sh
//go:embed scripts/lib/*.sh
//go:embed deploy/Caddyfile deploy/fleet.Containerfile deploy/fleet-motd.sh
//go:embed deploy/*.service deploy/*.timer deploy/journald.conf.d/*.conf
//go:embed all:config/default
//go:embed internal/release/cosign.lock
var OperatorFiles embed.FS
