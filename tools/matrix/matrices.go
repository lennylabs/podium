package main

// Matrix is one documented spec matrix the auditor knows about.
type Matrix struct {
	// ID is the section number (e.g., "§6.7.1").
	ID string
	// Title is a one-line description.
	Title string
	// Phase is the build phase under which cells of this matrix are
	// expected to be tested.
	Phase int
	// StubPrefix is the prefix used by `matrix scaffold` for generated
	// test function names.
	StubPrefix string
	// Axes is the list of axes the matrix spans. Cells = cartesian
	// product of every axis.
	Axes [][]string
}

// Cells returns the cartesian product across the matrix's axes.
func (m Matrix) Cells() [][]string {
	if len(m.Axes) == 0 {
		return nil
	}
	out := [][]string{{}}
	for _, axis := range m.Axes {
		next := make([][]string, 0, len(out)*len(axis))
		for _, prefix := range out {
			for _, value := range axis {
				cell := make([]string, len(prefix)+1)
				copy(cell, prefix)
				cell[len(prefix)] = value
				next = append(next, cell)
			}
		}
		out = next
	}
	return out
}

// KnownMatrices returns every spec matrix the auditor checks coverage
// for. Each entry is hardcoded against the spec's Markdown content;
// updates to the spec require updates here.
func KnownMatrices() []Matrix {
	return []Matrix{
		{
			ID:         "§6.7.1",
			Title:      "Capability matrix: per-(field, harness) adapter coverage",
			Phase:      13,
			StubPrefix: "Adapter_Capability",
			Axes: [][]string{
				// Axis 1: harness adapter values (§6.7).
				{
					"claude-code", "claude-desktop", "claude-cowork",
					"cursor", "codex", "opencode",
					"gemini", "pi", "hermes",
				},
				// Axis 2: the §6.7.1 capability rows that carry a
				// non-native cell: the frontmatter-field-fidelity rows,
				// the rule_mode rows, the hook_event row, and the skill
				// invocation row (invocation: user). The
				// type-materialization rows (skill, agent, and
				// mcp-server) are graded by TestCapabilityMatrix_Types
				// and are not audited here.
				{
					"description",
					"mcpServers",
					"delegates_to",
					"requiresApproval",
					"sandbox_profile",
					"rule_mode_always",
					"rule_mode_glob",
					"rule_mode_auto",
					"rule_mode_explicit",
					"hook_event",
					"invocation_user",
				},
			},
		},
		{
			ID:         "§6.10",
			Title:      "Error codes: every namespaced code has an envelope test",
			Phase:      2,
			StubPrefix: "ErrorEnvelope",
			Axes: [][]string{
				{
					"auth.untrusted_runtime",
					"auth.token_expired",
					"auth.forbidden",
					"auth.device_code_pending",
					"auth.csrf_invalid",
					"auth.exchange_failed",
					"config.invalid",
					"config.no_registry",
					"config.unknown_harness",
					"config.layer_path_ambiguous",
					"config.invalid_idp_group_mapping",
					"config.public_mode_with_idp",
					"config.identity_provider_removed",
					"config.invalid_sign_mode",
					"config.signature_provider_unavailable",
					"config.scim_store_unavailable",
					"config.scim_name_fold_collision",
					"config.invalid_scim_tokens",
					"config.audit_sink_unavailable",
					"config.audit_anchor_key_unavailable",
					"config.audit_anchor_key_shared",
					"config.invalid_layer_trust",
					"config.layer_keys_migration_required",
					"config.vector_store_unavailable",
					"config.store_from_newer_release",
					"config.attestation_policy_unavailable",
					"config.crypto_profile_violation",
					"ingest.lint_failed",
					"ingest.immutable_violation",
					"ingest.frozen",
					"ingest.public_mode_rejects_sensitive",
					"ingest.sandbox_profile_unenforceable",
					"ingest.webhook_invalid",
					"ingest.source_unreachable",
					"ingest.sign_failed",
					"ingest.attestation_missing",
					"ingest.attestation_mismatch",
					"ingest.attestation_stale",
					"ingest.attestation_invalid",
					"ingest.attestation_policy_invalid",
					"ingest.attestation_root_stale",
					"materialize.signature_invalid",
					"materialize.signature_missing",
					"materialize.runtime_unavailable",
					"materialize.sandbox_violation",
					"materialize.content_hash_mismatch",
					"materialize.stale_resolution",
					"materialize.request_mismatch",
					"materialize.record_version_unsupported",
					"materialize.attestation_missing",
					"materialize.attestation_invalid",
					"materialize.attestation_untrusted",
					"materialize.attestation_mismatch",
					"materialize.attestation_root_stale",
					"materialize.output_conflict",
					"materialize.crypto_profile_violation",
					"materialize.hook_failed",
					"quota.storage_exceeded",
					"quota.materialize_rate_exceeded",
					"mcp.unsupported_version",
					"network.registry_unreachable",
					"registry.unavailable",
					"registry.invalid_argument",
					"registry.not_found",
					"registry.read_only",
					"registry.overlap_rebuild_unavailable",
					"registry.reembed_unavailable",
					"registry.client_version_unsupported",
					"registry.request_too_large",
					"domain.not_found",
				},
			},
		},
		{
			ID:         "§4.6",
			Title:      "Visibility unions over {public, organization, groups, users}, the empty union included",
			Phase:      7,
			StubPrefix: "Visibility_Union",
			Axes: [][]string{
				// The subsets are enumerated explicitly so the scaffolded
				// names read clearly. "none" is the empty union: a stored
				// record setting no visibility field, which registration
				// reaches under a deployment default resolving to no field
				// and which the §7.3.1 update endpoint reaches by
				// withdrawing every member.
				{
					"none",
					"public",
					"organization",
					"groups",
					"users",
					"public_organization",
					"public_groups",
					"public_users",
					"organization_groups",
					"organization_users",
					"groups_users",
					"public_organization_groups",
					"public_organization_users",
					"public_groups_users",
					"organization_groups_users",
					"public_organization_groups_users",
				},
			},
		},
		{
			ID:         "§4.3.5",
			Title:      "Canonical hook events × claude-code adapter (✓ cells only)",
			Phase:      13,
			StubPrefix: "Hook_Event_ClaudeCode",
			Axes: [][]string{
				{
					"session_start", "session_end",
					"user_prompt_submit",
					"pre_tool_use", "post_tool_use", "post_tool_use_failure",
					"pre_shell_execution", "post_shell_execution",
					"pre_mcp_execution", "post_mcp_execution",
					"pre_read_file", "post_file_edit",
					"permission_request", "permission_denied",
					"subagent_start", "subagent_stop",
					"stop", "pre_compact", "post_compact",
					"notification",
				},
			},
		},
		{
			ID:         "§4.3",
			Title:      "rule_mode × first-class harness adapter",
			Phase:      13,
			StubPrefix: "RuleMode",
			Axes: [][]string{
				{"always", "glob", "auto", "explicit"},
				{
					"claude-code", "claude-desktop", "claude-cowork",
					"cursor", "codex", "opencode",
					"gemini", "pi", "hermes",
				},
			},
		},
	}
}
