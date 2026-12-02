-- A SQLite metadata store that the store package wrote before the per-layer
-- keys: tenants acme and globex, layers org-defaults and team-finance, and in
-- acme three versions with outbox rows, a dependency edge, an overlap record,
-- and an attestation link, dumped with the sqlite3 .dump command.
PRAGMA foreign_keys=OFF;
BEGIN TRANSACTION;
CREATE TABLE tenants (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			storage_quota INTEGER NOT NULL DEFAULT 0,
			search_qps_quota INTEGER NOT NULL DEFAULT 0,
			materialize_rate_quota INTEGER NOT NULL DEFAULT 0,
			audit_volume_quota INTEGER NOT NULL DEFAULT 0,
			max_user_layers INTEGER NOT NULL DEFAULT 0,
			expose_scope_preview INTEGER,
			active INTEGER NOT NULL DEFAULT 1,
			trust_floor_mode TEXT NOT NULL DEFAULT '',
			trust_floor_require_types TEXT NOT NULL DEFAULT '',
			trust_floor_signers TEXT NOT NULL DEFAULT ''
		);
INSERT INTO tenants VALUES('acme','acme',0,0,0,0,0,NULL,1,'','','');
INSERT INTO tenants VALUES('globex','globex',0,0,0,0,0,NULL,1,'','','');
CREATE TABLE manifests (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			content_hash TEXT NOT NULL,
			type TEXT NOT NULL,
			description TEXT,
			tags TEXT,
			sensitivity TEXT,
			layer TEXT,
			deprecated INTEGER NOT NULL DEFAULT 0,
			ingested_at TEXT NOT NULL,
			frontmatter BLOB,
			body BLOB,
			skill_raw BLOB,
			signature TEXT NOT NULL DEFAULT '',
			search_visibility TEXT NOT NULL DEFAULT '',
			resources BLOB,
			deprecated_at TEXT,
			deleted_at TEXT,
			package_digest TEXT NOT NULL DEFAULT '',
			attestation_outcome TEXT NOT NULL DEFAULT 'not_evaluated',
			attestation_failure TEXT NOT NULL DEFAULT '',
			attestation_evaluated_at TEXT,
			PRIMARY KEY (tenant_id, artifact_id, version)
		);
INSERT INTO manifests VALUES('acme','finance/ap/pay-invoice','1.0.0','sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','skill','','','','org-defaults',0,'2026-11-20T10:00:00Z',x'2d2d2d0a747970653a20736b696c6c0a2d2d2d0a',x'706179',NULL,'','',NULL,NULL,NULL,'','not_evaluated','',NULL);
INSERT INTO manifests VALUES('acme','finance/ap/pay-invoice','1.2.0','sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb','skill','','','','org-defaults',0,'2026-11-20T10:01:00Z',NULL,NULL,NULL,'','',NULL,NULL,NULL,'','not_evaluated','',NULL);
INSERT INTO manifests VALUES('acme','finance/close','2.0.0','sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc','rule','','','','team-finance',0,'2026-11-20T10:00:00Z',NULL,NULL,NULL,'','',NULL,NULL,NULL,'','not_evaluated','',NULL);
CREATE TABLE domains (
			tenant_id TEXT NOT NULL,
			layer TEXT NOT NULL,
			path TEXT NOT NULL,
			raw BLOB,
			deleted_at TEXT,
			PRIMARY KEY (tenant_id, layer, path)
		);
CREATE TABLE dependencies (
			tenant_id TEXT NOT NULL,
			from_artifact TEXT NOT NULL,
			to_artifact TEXT NOT NULL,
			kind TEXT NOT NULL,
			layer TEXT NOT NULL DEFAULT '',
			deleted_at TEXT
		);
INSERT INTO dependencies VALUES('acme','finance/close','finance/ap/pay-invoice','delegates_to','team-finance',NULL);
CREATE TABLE admin_grants (
			user_id TEXT NOT NULL,
			org_id TEXT NOT NULL,
			granted_at TEXT NOT NULL,
			PRIMARY KEY (user_id, org_id)
		);
CREATE TABLE operator_grants (
			identity TEXT PRIMARY KEY,
			granted_at TEXT NOT NULL
		);
CREATE TABLE layer_configs (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			source_type TEXT NOT NULL,
			repo TEXT NOT NULL DEFAULT '',
			ref TEXT NOT NULL DEFAULT '',
			root TEXT NOT NULL DEFAULT '',
			local_path TEXT NOT NULL DEFAULT '',
			ord INTEGER NOT NULL DEFAULT 0,
			user_defined INTEGER NOT NULL DEFAULT 0,
			owner TEXT NOT NULL DEFAULT '',
			public INTEGER NOT NULL DEFAULT 0,
			organization INTEGER NOT NULL DEFAULT 0,
			groups TEXT NOT NULL DEFAULT '',
			users TEXT NOT NULL DEFAULT '',
			webhook_secret TEXT NOT NULL DEFAULT '',
			last_ingested_ref TEXT NOT NULL DEFAULT '',
			force_push_policy TEXT NOT NULL DEFAULT '',
			git_provider TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			deleted_at TEXT,
			last_ingested_at TEXT,
			repo_userinfo TEXT,
			ingest_claim TEXT,
			trust_mode TEXT NOT NULL DEFAULT '',
			trust_requirements TEXT NOT NULL DEFAULT '',
			trust_require_types TEXT NOT NULL DEFAULT '',
			trust_layer_root TEXT NOT NULL DEFAULT '',
			attestation_mark TEXT,
			attested_commit TEXT NOT NULL DEFAULT '',
			attestation_status TEXT NOT NULL DEFAULT '',
			attestation_details TEXT NOT NULL DEFAULT '',
			attestation_dropped INTEGER NOT NULL DEFAULT 0,
			attestation_checked_at TEXT,
			visibility_source TEXT NOT NULL DEFAULT '',
			visibility_pending TEXT NOT NULL DEFAULT '',
			declared INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (tenant_id, id)
		);
INSERT INTO layer_configs VALUES('acme','org-defaults','local','','','','/srv/org-defaults',10,0,'',0,1,'','','','','','','2026-11-20T10:00:00Z',NULL,NULL,NULL,NULL,'','','','',NULL,'','','',0,NULL,'','',0);
INSERT INTO layer_configs VALUES('acme','team-finance','local','','','','/srv/team-finance',20,0,'',0,1,'','','','','','','2026-11-20T10:00:00Z',NULL,NULL,NULL,NULL,'','','','',NULL,'','','',0,NULL,'','',0);
INSERT INTO layer_configs VALUES('globex','org-defaults','local','','','','/srv/org-defaults',10,0,'',0,1,'','','','','','','2026-11-20T10:00:00Z',NULL,NULL,NULL,NULL,'','','','',NULL,'','','',0,NULL,'','',0);
INSERT INTO layer_configs VALUES('globex','team-finance','local','','','','/srv/team-finance',20,0,'',0,1,'','','','','','','2026-11-20T10:00:00Z',NULL,NULL,NULL,NULL,'','','','',NULL,'','','',0,NULL,'','',0);
CREATE TABLE vector_pending (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			text BLOB NOT NULL,
			enqueued_at TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_retry_at TEXT NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			layer TEXT NOT NULL DEFAULT '',
			held INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (tenant_id, artifact_id, version)
		);
INSERT INTO vector_pending VALUES('acme','finance/ap/pay-invoice','1.0.0',x'742066696e616e63652f61702f7061792d696e766f696365','2026-11-20T10:00:00Z',0,'2026-11-20T10:00:00Z','','org-defaults',0);
INSERT INTO vector_pending VALUES('acme','finance/ap/pay-invoice','1.2.0',x'742066696e616e63652f61702f7061792d696e766f696365','2026-11-20T10:00:00Z',0,'2026-11-20T10:00:00Z','','org-defaults',0);
INSERT INTO vector_pending VALUES('acme','finance/close','2.0.0',x'742066696e616e63652f636c6f7365','2026-11-20T10:00:00Z',0,'2026-11-20T10:00:00Z','','team-finance',0);
CREATE TABLE data_migrations (
			name TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL
		);
INSERT INTO data_migrations VALUES('content-hash-framing','2026-12-02T01:02:48.330177Z');
INSERT INTO data_migrations VALUES('package-digest','2026-12-02T01:02:48.330201Z');
INSERT INTO data_migrations VALUES('layer-order-scale','2026-12-02T01:02:48.330245Z');
CREATE TABLE semantic_overlap_records (
			tenant_id TEXT NOT NULL,
			owner_id TEXT NOT NULL,
			owner_version TEXT NOT NULL,
			peer_id TEXT NOT NULL,
			peer_version TEXT NOT NULL,
			similarity REAL NOT NULL,
			model_id TEXT NOT NULL DEFAULT '',
			computed_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, owner_id, peer_id)
		);
INSERT INTO semantic_overlap_records VALUES('acme','finance/close','2.0.0','finance/ap/pay-invoice','1.2.0',0.91,'m1','2026-11-20T10:00:00Z');
CREATE TABLE semantic_overlap_computations (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			model_id TEXT NOT NULL DEFAULT '',
			computed_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, artifact_id)
		);
INSERT INTO semantic_overlap_computations VALUES('acme','finance/close','2.0.0','m1','2026-11-20T10:00:00Z');
CREATE TABLE usage_daily (
			tenant_id TEXT NOT NULL,
			day TEXT NOT NULL,
			layer TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			client_kind TEXT NOT NULL,
			harness TEXT NOT NULL,
			loads INTEGER NOT NULL DEFAULT 0,
			syncs INTEGER NOT NULL DEFAULT 0,
			search_hits INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (tenant_id, day, layer, artifact_id, client_kind, harness)
		) WITHOUT ROWID;
CREATE TABLE vector_layer_marks (
		tenant_id TEXT PRIMARY KEY,
		marked_at TEXT NOT NULL
	);
CREATE TABLE vector_layer_repairs (
		tenant_id TEXT PRIMARY KEY,
		marked_at TEXT NOT NULL
	);
CREATE TABLE domain_embeddings_pending (
		tenant_id TEXT NOT NULL,
		layer TEXT NOT NULL,
		path TEXT NOT NULL,
		PRIMARY KEY (tenant_id, layer, path)
	);
CREATE TABLE attestations (
			tenant_id TEXT NOT NULL,
			digest TEXT NOT NULL,
			bundle BLOB NOT NULL,
			layer_id TEXT NOT NULL DEFAULT '',
			source_ref TEXT NOT NULL DEFAULT '',
			predicate_type TEXT NOT NULL DEFAULT '',
			instance TEXT NOT NULL DEFAULT '',
			source_repository TEXT NOT NULL DEFAULT '',
			source_repository_owner TEXT NOT NULL DEFAULT '',
			source_repository_ref TEXT NOT NULL DEFAULT '',
			signer_issuer TEXT NOT NULL DEFAULT '',
			signer_identity TEXT NOT NULL DEFAULT '',
			log_index BIGINT,
			attested_at TEXT NOT NULL,
			stored_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, digest)
		);
INSERT INTO attestations VALUES('acme','sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd',x'7b7d','team-finance','','https://slsa.dev/provenance/v1','public-good','','','','https://token.actions.githubusercontent.com','https://github.com/acme/finance/.github/workflows/release.yml@refs/heads/main',NULL,'2026-11-20T10:00:00Z','2026-11-20T10:00:00Z');
CREATE TABLE artifact_attestations (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			predicate_type TEXT NOT NULL,
			instance TEXT NOT NULL,
			signer_issuer TEXT NOT NULL,
			signer_identity TEXT NOT NULL,
			digest TEXT NOT NULL,
			verdict TEXT NOT NULL,
			verified_under TEXT NOT NULL DEFAULT '',
			linked_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity)
		);
INSERT INTO artifact_attestations VALUES('acme','finance/close','2.0.0','https://slsa.dev/provenance/v1','public-good','https://token.actions.githubusercontent.com','https://github.com/acme/finance/.github/workflows/release.yml@refs/heads/main','sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd','verified','','2026-11-20T10:00:00Z');
CREATE TABLE attestation_roots (
		instance TEXT PRIMARY KEY,
		root_digest TEXT NOT NULL,
		root_time TEXT NOT NULL
	);
CREATE TABLE scim_users (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			user_name TEXT NOT NULL,
			user_name_fold TEXT NOT NULL,
			external_id TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL DEFAULT '',
			active INTEGER NOT NULL,
			version BIGINT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, id)
		);
CREATE TABLE scim_groups (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			display_name TEXT NOT NULL,
			version BIGINT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, id)
		);
CREATE TABLE scim_group_members (
			tenant_id TEXT NOT NULL,
			group_id TEXT NOT NULL,
			user_id TEXT NOT NULL,
			ord BIGINT NOT NULL,
			PRIMARY KEY (tenant_id, group_id, user_id)
		);
CREATE INDEX idx_artifact_attestations_digest
			ON artifact_attestations(tenant_id, digest);
CREATE INDEX idx_manifests_tenant_type
			ON manifests(tenant_id, type);
CREATE INDEX idx_manifests_tenant_layer
			ON manifests(tenant_id, layer);
CREATE INDEX idx_domains_tenant_path
			ON domains(tenant_id, path);
CREATE INDEX idx_deps_to
			ON dependencies(tenant_id, to_artifact);
CREATE INDEX idx_vector_pending_due
			ON vector_pending((substr(next_retry_at, 1, 19) || '.' || substr(rtrim(substr(next_retry_at, 21), 'Z') || '000000000', 1, 9)));
CREATE UNIQUE INDEX idx_scim_users_name ON scim_users(tenant_id, user_name_fold);
CREATE UNIQUE INDEX idx_scim_groups_name ON scim_groups(tenant_id, display_name);
CREATE INDEX idx_scim_members_user ON scim_group_members(tenant_id, user_id);
COMMIT;
