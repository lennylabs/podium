-- A Postgres metadata store that the store package wrote before the per-layer
-- keys, with the rows of sqlite-main.sql, dumped with pg_dump --inserts
-- --no-owner --no-privileges. The psql restrict lines are removed.
--
-- PostgreSQL database dump
--


-- Dumped from database version 16.15 (Debian 16.15-1.pgdg12+2)
-- Dumped by pg_dump version 16.15 (Debian 16.15-1.pgdg12+2)

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: org_acme; Type: SCHEMA; Schema: -; Owner: -
--

CREATE SCHEMA org_acme;


--
-- Name: org_globex; Type: SCHEMA; Schema: -; Owner: -
--

CREATE SCHEMA org_globex;


SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: admin_grants; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.admin_grants (
    user_id text NOT NULL,
    org_id text NOT NULL,
    granted_at timestamp with time zone NOT NULL
);


--
-- Name: artifact_attestations; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.artifact_attestations (
    tenant_id text NOT NULL,
    artifact_id text NOT NULL,
    version text NOT NULL,
    predicate_type text NOT NULL,
    instance text NOT NULL,
    signer_issuer text NOT NULL,
    signer_identity text NOT NULL,
    digest text NOT NULL,
    verdict text NOT NULL,
    verified_under text DEFAULT ''::text NOT NULL,
    linked_at timestamp with time zone NOT NULL
);


--
-- Name: attestations; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.attestations (
    tenant_id text NOT NULL,
    digest text NOT NULL,
    bundle bytea NOT NULL,
    layer_id text DEFAULT ''::text NOT NULL,
    source_ref text DEFAULT ''::text NOT NULL,
    predicate_type text DEFAULT ''::text NOT NULL,
    instance text DEFAULT ''::text NOT NULL,
    source_repository text DEFAULT ''::text NOT NULL,
    source_repository_owner text DEFAULT ''::text NOT NULL,
    source_repository_ref text DEFAULT ''::text NOT NULL,
    signer_issuer text DEFAULT ''::text NOT NULL,
    signer_identity text DEFAULT ''::text NOT NULL,
    log_index bigint,
    attested_at timestamp with time zone NOT NULL,
    stored_at timestamp with time zone NOT NULL
);


--
-- Name: dependencies; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.dependencies (
    tenant_id text NOT NULL,
    from_artifact text NOT NULL,
    to_artifact text NOT NULL,
    kind text NOT NULL,
    layer text DEFAULT ''::text NOT NULL,
    deleted_at timestamp with time zone
);


--
-- Name: domain_embeddings_pending; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.domain_embeddings_pending (
    tenant_id text NOT NULL,
    layer text NOT NULL,
    path text NOT NULL
);


--
-- Name: domains; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.domains (
    tenant_id text NOT NULL,
    layer text NOT NULL,
    path text NOT NULL,
    raw bytea,
    deleted_at timestamp with time zone
);


--
-- Name: layer_configs; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.layer_configs (
    tenant_id text NOT NULL,
    id text NOT NULL,
    source_type text NOT NULL,
    repo text DEFAULT ''::text NOT NULL,
    ref text DEFAULT ''::text NOT NULL,
    root text DEFAULT ''::text NOT NULL,
    local_path text DEFAULT ''::text NOT NULL,
    ord bigint DEFAULT 0 NOT NULL,
    user_defined boolean DEFAULT false NOT NULL,
    owner text DEFAULT ''::text NOT NULL,
    public boolean DEFAULT false NOT NULL,
    organization boolean DEFAULT false NOT NULL,
    groups text DEFAULT ''::text NOT NULL,
    users text DEFAULT ''::text NOT NULL,
    webhook_secret text DEFAULT ''::text NOT NULL,
    last_ingested_ref text DEFAULT ''::text NOT NULL,
    force_push_policy text DEFAULT ''::text NOT NULL,
    git_provider text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    deleted_at timestamp with time zone,
    last_ingested_at timestamp with time zone,
    repo_userinfo text,
    ingest_claim text,
    trust_mode text DEFAULT ''::text NOT NULL,
    trust_requirements text DEFAULT ''::text NOT NULL,
    trust_require_types text DEFAULT ''::text NOT NULL,
    trust_layer_root text DEFAULT ''::text NOT NULL,
    attestation_mark timestamp with time zone,
    attested_commit text DEFAULT ''::text NOT NULL,
    attestation_status text DEFAULT ''::text NOT NULL,
    attestation_details text DEFAULT ''::text NOT NULL,
    attestation_dropped bigint DEFAULT 0 NOT NULL,
    attestation_checked_at timestamp with time zone,
    visibility_source text DEFAULT ''::text NOT NULL,
    visibility_pending text DEFAULT ''::text NOT NULL,
    declared boolean DEFAULT false NOT NULL
);


--
-- Name: manifests; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.manifests (
    tenant_id text NOT NULL,
    artifact_id text NOT NULL,
    version text NOT NULL,
    content_hash text NOT NULL,
    type text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    tags text DEFAULT ''::text NOT NULL,
    sensitivity text DEFAULT ''::text NOT NULL,
    layer text DEFAULT ''::text NOT NULL,
    deprecated boolean DEFAULT false NOT NULL,
    ingested_at timestamp with time zone NOT NULL,
    frontmatter bytea,
    body bytea,
    skill_raw bytea,
    signature text DEFAULT ''::text NOT NULL,
    search_visibility text DEFAULT ''::text NOT NULL,
    resources bytea,
    deprecated_at timestamp with time zone,
    deleted_at timestamp with time zone,
    package_digest text DEFAULT ''::text NOT NULL,
    attestation_outcome text DEFAULT 'not_evaluated'::text NOT NULL,
    attestation_failure text DEFAULT ''::text NOT NULL,
    attestation_evaluated_at timestamp with time zone
);


--
-- Name: scim_group_members; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.scim_group_members (
    tenant_id text NOT NULL,
    group_id text NOT NULL,
    user_id text NOT NULL,
    ord bigint NOT NULL
);


--
-- Name: scim_groups; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.scim_groups (
    tenant_id text NOT NULL,
    id text NOT NULL,
    display_name text NOT NULL,
    version bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL
);


--
-- Name: scim_users; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.scim_users (
    tenant_id text NOT NULL,
    id text NOT NULL,
    user_name text NOT NULL,
    user_name_fold text NOT NULL,
    external_id text DEFAULT ''::text NOT NULL,
    email text DEFAULT ''::text NOT NULL,
    active boolean NOT NULL,
    version bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL
);


--
-- Name: semantic_overlap_computations; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.semantic_overlap_computations (
    tenant_id text NOT NULL,
    artifact_id text NOT NULL,
    version text NOT NULL,
    model_id text DEFAULT ''::text NOT NULL,
    computed_at timestamp with time zone NOT NULL
);


--
-- Name: semantic_overlap_records; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.semantic_overlap_records (
    tenant_id text NOT NULL,
    owner_id text NOT NULL,
    owner_version text NOT NULL,
    peer_id text NOT NULL,
    peer_version text NOT NULL,
    similarity double precision NOT NULL,
    model_id text DEFAULT ''::text NOT NULL,
    computed_at timestamp with time zone NOT NULL
);


--
-- Name: usage_daily; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.usage_daily (
    tenant_id text NOT NULL,
    day date NOT NULL,
    layer text NOT NULL,
    artifact_id text NOT NULL,
    client_kind text NOT NULL,
    harness text NOT NULL,
    loads bigint DEFAULT 0 NOT NULL,
    syncs bigint DEFAULT 0 NOT NULL,
    search_hits bigint DEFAULT 0 NOT NULL
);


--
-- Name: vector_layer_marks; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.vector_layer_marks (
    tenant_id text NOT NULL,
    marked_at text NOT NULL
);


--
-- Name: vector_layer_repairs; Type: TABLE; Schema: org_acme; Owner: -
--

CREATE TABLE org_acme.vector_layer_repairs (
    tenant_id text NOT NULL,
    marked_at text NOT NULL
);


--
-- Name: admin_grants; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.admin_grants (
    user_id text NOT NULL,
    org_id text NOT NULL,
    granted_at timestamp with time zone NOT NULL
);


--
-- Name: artifact_attestations; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.artifact_attestations (
    tenant_id text NOT NULL,
    artifact_id text NOT NULL,
    version text NOT NULL,
    predicate_type text NOT NULL,
    instance text NOT NULL,
    signer_issuer text NOT NULL,
    signer_identity text NOT NULL,
    digest text NOT NULL,
    verdict text NOT NULL,
    verified_under text DEFAULT ''::text NOT NULL,
    linked_at timestamp with time zone NOT NULL
);


--
-- Name: attestations; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.attestations (
    tenant_id text NOT NULL,
    digest text NOT NULL,
    bundle bytea NOT NULL,
    layer_id text DEFAULT ''::text NOT NULL,
    source_ref text DEFAULT ''::text NOT NULL,
    predicate_type text DEFAULT ''::text NOT NULL,
    instance text DEFAULT ''::text NOT NULL,
    source_repository text DEFAULT ''::text NOT NULL,
    source_repository_owner text DEFAULT ''::text NOT NULL,
    source_repository_ref text DEFAULT ''::text NOT NULL,
    signer_issuer text DEFAULT ''::text NOT NULL,
    signer_identity text DEFAULT ''::text NOT NULL,
    log_index bigint,
    attested_at timestamp with time zone NOT NULL,
    stored_at timestamp with time zone NOT NULL
);


--
-- Name: dependencies; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.dependencies (
    tenant_id text NOT NULL,
    from_artifact text NOT NULL,
    to_artifact text NOT NULL,
    kind text NOT NULL,
    layer text DEFAULT ''::text NOT NULL,
    deleted_at timestamp with time zone
);


--
-- Name: domain_embeddings_pending; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.domain_embeddings_pending (
    tenant_id text NOT NULL,
    layer text NOT NULL,
    path text NOT NULL
);


--
-- Name: domains; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.domains (
    tenant_id text NOT NULL,
    layer text NOT NULL,
    path text NOT NULL,
    raw bytea,
    deleted_at timestamp with time zone
);


--
-- Name: layer_configs; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.layer_configs (
    tenant_id text NOT NULL,
    id text NOT NULL,
    source_type text NOT NULL,
    repo text DEFAULT ''::text NOT NULL,
    ref text DEFAULT ''::text NOT NULL,
    root text DEFAULT ''::text NOT NULL,
    local_path text DEFAULT ''::text NOT NULL,
    ord bigint DEFAULT 0 NOT NULL,
    user_defined boolean DEFAULT false NOT NULL,
    owner text DEFAULT ''::text NOT NULL,
    public boolean DEFAULT false NOT NULL,
    organization boolean DEFAULT false NOT NULL,
    groups text DEFAULT ''::text NOT NULL,
    users text DEFAULT ''::text NOT NULL,
    webhook_secret text DEFAULT ''::text NOT NULL,
    last_ingested_ref text DEFAULT ''::text NOT NULL,
    force_push_policy text DEFAULT ''::text NOT NULL,
    git_provider text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    deleted_at timestamp with time zone,
    last_ingested_at timestamp with time zone,
    repo_userinfo text,
    ingest_claim text,
    trust_mode text DEFAULT ''::text NOT NULL,
    trust_requirements text DEFAULT ''::text NOT NULL,
    trust_require_types text DEFAULT ''::text NOT NULL,
    trust_layer_root text DEFAULT ''::text NOT NULL,
    attestation_mark timestamp with time zone,
    attested_commit text DEFAULT ''::text NOT NULL,
    attestation_status text DEFAULT ''::text NOT NULL,
    attestation_details text DEFAULT ''::text NOT NULL,
    attestation_dropped bigint DEFAULT 0 NOT NULL,
    attestation_checked_at timestamp with time zone,
    visibility_source text DEFAULT ''::text NOT NULL,
    visibility_pending text DEFAULT ''::text NOT NULL,
    declared boolean DEFAULT false NOT NULL
);


--
-- Name: manifests; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.manifests (
    tenant_id text NOT NULL,
    artifact_id text NOT NULL,
    version text NOT NULL,
    content_hash text NOT NULL,
    type text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    tags text DEFAULT ''::text NOT NULL,
    sensitivity text DEFAULT ''::text NOT NULL,
    layer text DEFAULT ''::text NOT NULL,
    deprecated boolean DEFAULT false NOT NULL,
    ingested_at timestamp with time zone NOT NULL,
    frontmatter bytea,
    body bytea,
    skill_raw bytea,
    signature text DEFAULT ''::text NOT NULL,
    search_visibility text DEFAULT ''::text NOT NULL,
    resources bytea,
    deprecated_at timestamp with time zone,
    deleted_at timestamp with time zone,
    package_digest text DEFAULT ''::text NOT NULL,
    attestation_outcome text DEFAULT 'not_evaluated'::text NOT NULL,
    attestation_failure text DEFAULT ''::text NOT NULL,
    attestation_evaluated_at timestamp with time zone
);


--
-- Name: scim_group_members; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.scim_group_members (
    tenant_id text NOT NULL,
    group_id text NOT NULL,
    user_id text NOT NULL,
    ord bigint NOT NULL
);


--
-- Name: scim_groups; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.scim_groups (
    tenant_id text NOT NULL,
    id text NOT NULL,
    display_name text NOT NULL,
    version bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL
);


--
-- Name: scim_users; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.scim_users (
    tenant_id text NOT NULL,
    id text NOT NULL,
    user_name text NOT NULL,
    user_name_fold text NOT NULL,
    external_id text DEFAULT ''::text NOT NULL,
    email text DEFAULT ''::text NOT NULL,
    active boolean NOT NULL,
    version bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL
);


--
-- Name: semantic_overlap_computations; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.semantic_overlap_computations (
    tenant_id text NOT NULL,
    artifact_id text NOT NULL,
    version text NOT NULL,
    model_id text DEFAULT ''::text NOT NULL,
    computed_at timestamp with time zone NOT NULL
);


--
-- Name: semantic_overlap_records; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.semantic_overlap_records (
    tenant_id text NOT NULL,
    owner_id text NOT NULL,
    owner_version text NOT NULL,
    peer_id text NOT NULL,
    peer_version text NOT NULL,
    similarity double precision NOT NULL,
    model_id text DEFAULT ''::text NOT NULL,
    computed_at timestamp with time zone NOT NULL
);


--
-- Name: usage_daily; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.usage_daily (
    tenant_id text NOT NULL,
    day date NOT NULL,
    layer text NOT NULL,
    artifact_id text NOT NULL,
    client_kind text NOT NULL,
    harness text NOT NULL,
    loads bigint DEFAULT 0 NOT NULL,
    syncs bigint DEFAULT 0 NOT NULL,
    search_hits bigint DEFAULT 0 NOT NULL
);


--
-- Name: vector_layer_marks; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.vector_layer_marks (
    tenant_id text NOT NULL,
    marked_at text NOT NULL
);


--
-- Name: vector_layer_repairs; Type: TABLE; Schema: org_globex; Owner: -
--

CREATE TABLE org_globex.vector_layer_repairs (
    tenant_id text NOT NULL,
    marked_at text NOT NULL
);


--
-- Name: attestation_roots; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.attestation_roots (
    instance text NOT NULL,
    root_digest text NOT NULL,
    root_time timestamp with time zone NOT NULL
);


--
-- Name: data_migrations; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.data_migrations (
    name text NOT NULL,
    applied_at timestamp with time zone NOT NULL
);


--
-- Name: operator_grants; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.operator_grants (
    identity text NOT NULL,
    granted_at timestamp with time zone NOT NULL
);


--
-- Name: tenants; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.tenants (
    id text NOT NULL,
    name text NOT NULL,
    storage_quota bigint DEFAULT 0 NOT NULL,
    search_qps_quota bigint DEFAULT 0 NOT NULL,
    materialize_rate_quota bigint DEFAULT 0 NOT NULL,
    audit_volume_quota bigint DEFAULT 0 NOT NULL,
    max_user_layers bigint DEFAULT 0 NOT NULL,
    expose_scope_preview boolean,
    active boolean DEFAULT true NOT NULL,
    trust_floor_mode text DEFAULT ''::text NOT NULL,
    trust_floor_require_types text DEFAULT ''::text NOT NULL,
    trust_floor_signers text DEFAULT ''::text NOT NULL
);

ALTER TABLE ONLY public.tenants FORCE ROW LEVEL SECURITY;


--
-- Name: vector_pending; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.vector_pending (
    tenant_id text NOT NULL,
    artifact_id text NOT NULL,
    version text NOT NULL,
    text bytea NOT NULL,
    enqueued_at timestamp with time zone NOT NULL,
    attempts bigint DEFAULT 0 NOT NULL,
    next_retry_at timestamp with time zone NOT NULL,
    last_error text DEFAULT ''::text NOT NULL,
    layer text DEFAULT ''::text NOT NULL,
    held boolean DEFAULT false NOT NULL
);


--
-- Data for Name: admin_grants; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: artifact_attestations; Type: TABLE DATA; Schema: org_acme; Owner: -
--

INSERT INTO org_acme.artifact_attestations VALUES ('acme', 'finance/close', '2.0.0', 'https://slsa.dev/provenance/v1', 'public-good', 'https://token.actions.githubusercontent.com', 'https://github.com/acme/finance/.github/workflows/release.yml@refs/heads/main', 'sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd', 'verified', '', '2026-11-20 10:00:00+00');


--
-- Data for Name: attestations; Type: TABLE DATA; Schema: org_acme; Owner: -
--

INSERT INTO org_acme.attestations VALUES ('acme', 'sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd', '\x7b7d', 'team-finance', '', 'https://slsa.dev/provenance/v1', 'public-good', '', '', '', 'https://token.actions.githubusercontent.com', 'https://github.com/acme/finance/.github/workflows/release.yml@refs/heads/main', NULL, '2026-11-20 10:00:00+00', '2026-11-20 10:00:00+00');


--
-- Data for Name: dependencies; Type: TABLE DATA; Schema: org_acme; Owner: -
--

INSERT INTO org_acme.dependencies VALUES ('acme', 'finance/close', 'finance/ap/pay-invoice', 'delegates_to', 'team-finance', NULL);


--
-- Data for Name: domain_embeddings_pending; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: domains; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: layer_configs; Type: TABLE DATA; Schema: org_acme; Owner: -
--

INSERT INTO org_acme.layer_configs VALUES ('acme', 'org-defaults', 'local', '', '', '', '/srv/org-defaults', 10, false, '', false, true, '', '', '', '', '', '', '2026-11-20 10:00:00+00', NULL, NULL, NULL, NULL, '', '', '', '', NULL, '', '', '', 0, NULL, '', '', false);
INSERT INTO org_acme.layer_configs VALUES ('acme', 'team-finance', 'local', '', '', '', '/srv/team-finance', 20, false, '', false, true, '', '', '', '', '', '', '2026-11-20 10:00:00+00', NULL, NULL, NULL, NULL, '', '', '', '', NULL, '', '', '', 0, NULL, '', '', false);


--
-- Data for Name: manifests; Type: TABLE DATA; Schema: org_acme; Owner: -
--

INSERT INTO org_acme.manifests VALUES ('acme', 'finance/ap/pay-invoice', '1.0.0', 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'skill', '', '', '', 'org-defaults', false, '2026-11-20 10:00:00+00', '\x2d2d2d0a747970653a20736b696c6c0a2d2d2d0a', '\x706179', NULL, '', '', NULL, NULL, NULL, '', 'not_evaluated', '', NULL);
INSERT INTO org_acme.manifests VALUES ('acme', 'finance/ap/pay-invoice', '1.2.0', 'sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'skill', '', '', '', 'org-defaults', false, '2026-11-20 10:01:00+00', NULL, NULL, NULL, '', '', NULL, NULL, NULL, '', 'not_evaluated', '', NULL);
INSERT INTO org_acme.manifests VALUES ('acme', 'finance/close', '2.0.0', 'sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc', 'rule', '', '', '', 'team-finance', false, '2026-11-20 10:00:00+00', NULL, NULL, NULL, '', '', NULL, NULL, NULL, '', 'not_evaluated', '', NULL);


--
-- Data for Name: scim_group_members; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: scim_groups; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: scim_users; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: semantic_overlap_computations; Type: TABLE DATA; Schema: org_acme; Owner: -
--

INSERT INTO org_acme.semantic_overlap_computations VALUES ('acme', 'finance/close', '2.0.0', 'm1', '2026-11-20 10:00:00+00');


--
-- Data for Name: semantic_overlap_records; Type: TABLE DATA; Schema: org_acme; Owner: -
--

INSERT INTO org_acme.semantic_overlap_records VALUES ('acme', 'finance/close', '2.0.0', 'finance/ap/pay-invoice', '1.2.0', 0.91, 'm1', '2026-11-20 10:00:00+00');


--
-- Data for Name: usage_daily; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: vector_layer_marks; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: vector_layer_repairs; Type: TABLE DATA; Schema: org_acme; Owner: -
--



--
-- Data for Name: admin_grants; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: artifact_attestations; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: attestations; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: dependencies; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: domain_embeddings_pending; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: domains; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: layer_configs; Type: TABLE DATA; Schema: org_globex; Owner: -
--

INSERT INTO org_globex.layer_configs VALUES ('globex', 'org-defaults', 'local', '', '', '', '/srv/org-defaults', 10, false, '', false, true, '', '', '', '', '', '', '2026-11-20 10:00:00+00', NULL, NULL, NULL, NULL, '', '', '', '', NULL, '', '', '', 0, NULL, '', '', false);
INSERT INTO org_globex.layer_configs VALUES ('globex', 'team-finance', 'local', '', '', '', '/srv/team-finance', 20, false, '', false, true, '', '', '', '', '', '', '2026-11-20 10:00:00+00', NULL, NULL, NULL, NULL, '', '', '', '', NULL, '', '', '', 0, NULL, '', '', false);


--
-- Data for Name: manifests; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: scim_group_members; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: scim_groups; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: scim_users; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: semantic_overlap_computations; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: semantic_overlap_records; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: usage_daily; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: vector_layer_marks; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: vector_layer_repairs; Type: TABLE DATA; Schema: org_globex; Owner: -
--



--
-- Data for Name: attestation_roots; Type: TABLE DATA; Schema: public; Owner: -
--



--
-- Data for Name: data_migrations; Type: TABLE DATA; Schema: public; Owner: -
--

INSERT INTO public.data_migrations VALUES ('content-hash-framing', '2026-12-02 01:02:50.025251+00');
INSERT INTO public.data_migrations VALUES ('package-digest', '2026-12-02 01:02:50.026168+00');
INSERT INTO public.data_migrations VALUES ('layer-order-scale', '2026-12-02 01:02:50.026725+00');


--
-- Data for Name: operator_grants; Type: TABLE DATA; Schema: public; Owner: -
--



--
-- Data for Name: tenants; Type: TABLE DATA; Schema: public; Owner: -
--

INSERT INTO public.tenants VALUES ('acme', 'acme', 0, 0, 0, 0, 0, NULL, true, '', '', '');
INSERT INTO public.tenants VALUES ('globex', 'globex', 0, 0, 0, 0, 0, NULL, true, '', '', '');


--
-- Data for Name: vector_pending; Type: TABLE DATA; Schema: public; Owner: -
--

INSERT INTO public.vector_pending VALUES ('acme', 'finance/ap/pay-invoice', '1.0.0', '\x742066696e616e63652f61702f7061792d696e766f696365', '2026-11-20 10:00:00+00', 0, '2026-11-20 10:00:00+00', '', 'org-defaults', false);
INSERT INTO public.vector_pending VALUES ('acme', 'finance/ap/pay-invoice', '1.2.0', '\x742066696e616e63652f61702f7061792d696e766f696365', '2026-11-20 10:00:00+00', 0, '2026-11-20 10:00:00+00', '', 'org-defaults', false);
INSERT INTO public.vector_pending VALUES ('acme', 'finance/close', '2.0.0', '\x742066696e616e63652f636c6f7365', '2026-11-20 10:00:00+00', 0, '2026-11-20 10:00:00+00', '', 'team-finance', false);


--
-- Name: admin_grants admin_grants_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.admin_grants
    ADD CONSTRAINT admin_grants_pkey PRIMARY KEY (user_id, org_id);


--
-- Name: artifact_attestations artifact_attestations_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.artifact_attestations
    ADD CONSTRAINT artifact_attestations_pkey PRIMARY KEY (tenant_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity);


--
-- Name: attestations attestations_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.attestations
    ADD CONSTRAINT attestations_pkey PRIMARY KEY (tenant_id, digest);


--
-- Name: domain_embeddings_pending domain_embeddings_pending_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.domain_embeddings_pending
    ADD CONSTRAINT domain_embeddings_pending_pkey PRIMARY KEY (tenant_id, layer, path);


--
-- Name: domains domains_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.domains
    ADD CONSTRAINT domains_pkey PRIMARY KEY (tenant_id, layer, path);


--
-- Name: layer_configs layer_configs_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.layer_configs
    ADD CONSTRAINT layer_configs_pkey PRIMARY KEY (tenant_id, id);


--
-- Name: manifests manifests_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.manifests
    ADD CONSTRAINT manifests_pkey PRIMARY KEY (tenant_id, artifact_id, version);


--
-- Name: scim_group_members scim_group_members_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.scim_group_members
    ADD CONSTRAINT scim_group_members_pkey PRIMARY KEY (tenant_id, group_id, user_id);


--
-- Name: scim_groups scim_groups_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.scim_groups
    ADD CONSTRAINT scim_groups_pkey PRIMARY KEY (tenant_id, id);


--
-- Name: scim_users scim_users_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.scim_users
    ADD CONSTRAINT scim_users_pkey PRIMARY KEY (tenant_id, id);


--
-- Name: semantic_overlap_computations semantic_overlap_computations_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.semantic_overlap_computations
    ADD CONSTRAINT semantic_overlap_computations_pkey PRIMARY KEY (tenant_id, artifact_id);


--
-- Name: semantic_overlap_records semantic_overlap_records_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.semantic_overlap_records
    ADD CONSTRAINT semantic_overlap_records_pkey PRIMARY KEY (tenant_id, owner_id, peer_id);


--
-- Name: usage_daily usage_daily_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.usage_daily
    ADD CONSTRAINT usage_daily_pkey PRIMARY KEY (tenant_id, day, layer, artifact_id, client_kind, harness);


--
-- Name: vector_layer_marks vector_layer_marks_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.vector_layer_marks
    ADD CONSTRAINT vector_layer_marks_pkey PRIMARY KEY (tenant_id);


--
-- Name: vector_layer_repairs vector_layer_repairs_pkey; Type: CONSTRAINT; Schema: org_acme; Owner: -
--

ALTER TABLE ONLY org_acme.vector_layer_repairs
    ADD CONSTRAINT vector_layer_repairs_pkey PRIMARY KEY (tenant_id);


--
-- Name: admin_grants admin_grants_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.admin_grants
    ADD CONSTRAINT admin_grants_pkey PRIMARY KEY (user_id, org_id);


--
-- Name: artifact_attestations artifact_attestations_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.artifact_attestations
    ADD CONSTRAINT artifact_attestations_pkey PRIMARY KEY (tenant_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity);


--
-- Name: attestations attestations_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.attestations
    ADD CONSTRAINT attestations_pkey PRIMARY KEY (tenant_id, digest);


--
-- Name: domain_embeddings_pending domain_embeddings_pending_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.domain_embeddings_pending
    ADD CONSTRAINT domain_embeddings_pending_pkey PRIMARY KEY (tenant_id, layer, path);


--
-- Name: domains domains_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.domains
    ADD CONSTRAINT domains_pkey PRIMARY KEY (tenant_id, layer, path);


--
-- Name: layer_configs layer_configs_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.layer_configs
    ADD CONSTRAINT layer_configs_pkey PRIMARY KEY (tenant_id, id);


--
-- Name: manifests manifests_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.manifests
    ADD CONSTRAINT manifests_pkey PRIMARY KEY (tenant_id, artifact_id, version);


--
-- Name: scim_group_members scim_group_members_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.scim_group_members
    ADD CONSTRAINT scim_group_members_pkey PRIMARY KEY (tenant_id, group_id, user_id);


--
-- Name: scim_groups scim_groups_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.scim_groups
    ADD CONSTRAINT scim_groups_pkey PRIMARY KEY (tenant_id, id);


--
-- Name: scim_users scim_users_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.scim_users
    ADD CONSTRAINT scim_users_pkey PRIMARY KEY (tenant_id, id);


--
-- Name: semantic_overlap_computations semantic_overlap_computations_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.semantic_overlap_computations
    ADD CONSTRAINT semantic_overlap_computations_pkey PRIMARY KEY (tenant_id, artifact_id);


--
-- Name: semantic_overlap_records semantic_overlap_records_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.semantic_overlap_records
    ADD CONSTRAINT semantic_overlap_records_pkey PRIMARY KEY (tenant_id, owner_id, peer_id);


--
-- Name: usage_daily usage_daily_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.usage_daily
    ADD CONSTRAINT usage_daily_pkey PRIMARY KEY (tenant_id, day, layer, artifact_id, client_kind, harness);


--
-- Name: vector_layer_marks vector_layer_marks_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.vector_layer_marks
    ADD CONSTRAINT vector_layer_marks_pkey PRIMARY KEY (tenant_id);


--
-- Name: vector_layer_repairs vector_layer_repairs_pkey; Type: CONSTRAINT; Schema: org_globex; Owner: -
--

ALTER TABLE ONLY org_globex.vector_layer_repairs
    ADD CONSTRAINT vector_layer_repairs_pkey PRIMARY KEY (tenant_id);


--
-- Name: attestation_roots attestation_roots_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.attestation_roots
    ADD CONSTRAINT attestation_roots_pkey PRIMARY KEY (instance);


--
-- Name: data_migrations data_migrations_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.data_migrations
    ADD CONSTRAINT data_migrations_pkey PRIMARY KEY (name);


--
-- Name: operator_grants operator_grants_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.operator_grants
    ADD CONSTRAINT operator_grants_pkey PRIMARY KEY (identity);


--
-- Name: tenants tenants_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.tenants
    ADD CONSTRAINT tenants_pkey PRIMARY KEY (id);


--
-- Name: vector_pending vector_pending_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.vector_pending
    ADD CONSTRAINT vector_pending_pkey PRIMARY KEY (tenant_id, artifact_id, version);


--
-- Name: idx_artifact_attestations_digest; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE INDEX idx_artifact_attestations_digest ON org_acme.artifact_attestations USING btree (tenant_id, digest);


--
-- Name: idx_deps_to; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE INDEX idx_deps_to ON org_acme.dependencies USING btree (tenant_id, to_artifact);


--
-- Name: idx_domains_tenant_path; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE INDEX idx_domains_tenant_path ON org_acme.domains USING btree (tenant_id, path);


--
-- Name: idx_manifests_tenant_layer; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE INDEX idx_manifests_tenant_layer ON org_acme.manifests USING btree (tenant_id, layer);


--
-- Name: idx_manifests_tenant_type; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE INDEX idx_manifests_tenant_type ON org_acme.manifests USING btree (tenant_id, type);


--
-- Name: idx_scim_groups_name; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE UNIQUE INDEX idx_scim_groups_name ON org_acme.scim_groups USING btree (tenant_id, display_name);


--
-- Name: idx_scim_members_user; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE INDEX idx_scim_members_user ON org_acme.scim_group_members USING btree (tenant_id, user_id);


--
-- Name: idx_scim_users_name; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE UNIQUE INDEX idx_scim_users_name ON org_acme.scim_users USING btree (tenant_id, user_name_fold);


--
-- Name: idx_usage_daily_artifact; Type: INDEX; Schema: org_acme; Owner: -
--

CREATE INDEX idx_usage_daily_artifact ON org_acme.usage_daily USING btree (tenant_id, artifact_id, day);


--
-- Name: idx_artifact_attestations_digest; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE INDEX idx_artifact_attestations_digest ON org_globex.artifact_attestations USING btree (tenant_id, digest);


--
-- Name: idx_deps_to; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE INDEX idx_deps_to ON org_globex.dependencies USING btree (tenant_id, to_artifact);


--
-- Name: idx_domains_tenant_path; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE INDEX idx_domains_tenant_path ON org_globex.domains USING btree (tenant_id, path);


--
-- Name: idx_manifests_tenant_layer; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE INDEX idx_manifests_tenant_layer ON org_globex.manifests USING btree (tenant_id, layer);


--
-- Name: idx_manifests_tenant_type; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE INDEX idx_manifests_tenant_type ON org_globex.manifests USING btree (tenant_id, type);


--
-- Name: idx_scim_groups_name; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE UNIQUE INDEX idx_scim_groups_name ON org_globex.scim_groups USING btree (tenant_id, display_name);


--
-- Name: idx_scim_members_user; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE INDEX idx_scim_members_user ON org_globex.scim_group_members USING btree (tenant_id, user_id);


--
-- Name: idx_scim_users_name; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE UNIQUE INDEX idx_scim_users_name ON org_globex.scim_users USING btree (tenant_id, user_name_fold);


--
-- Name: idx_usage_daily_artifact; Type: INDEX; Schema: org_globex; Owner: -
--

CREATE INDEX idx_usage_daily_artifact ON org_globex.usage_daily USING btree (tenant_id, artifact_id, day);


--
-- Name: idx_vector_pending_next_retry; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_vector_pending_next_retry ON public.vector_pending USING btree (next_retry_at);


--
-- Name: tenants; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.tenants ENABLE ROW LEVEL SECURITY;

--
-- Name: tenants tenants_org_isolation; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY tenants_org_isolation ON public.tenants USING (((id = current_setting('podium.org_id'::text, true)) OR (current_setting('podium.org_id'::text, true) = '*operator-list*'::text))) WITH CHECK ((id = current_setting('podium.org_id'::text, true)));


--
-- Name: vector_pending; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.vector_pending ENABLE ROW LEVEL SECURITY;

--
-- Name: vector_pending vector_pending_org_isolation; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY vector_pending_org_isolation ON public.vector_pending USING ((tenant_id = current_setting('podium.org_id'::text, true))) WITH CHECK ((tenant_id = current_setting('podium.org_id'::text, true)));


--
-- PostgreSQL database dump complete
--


