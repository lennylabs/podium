// The registry HTTP client. The UI holds no privileged access: every call
// here is the call an SDK would make against the same endpoint (§13.10), and
// the page is served from the registry's own origin, so every path is
// relative and no API base URL is configurable.

/** The registry paths the UI calls. No authentication route is spelled
 * here: the posture read reports the sign-in and sign-out paths, and the
 * bundle uses what it reports. */
export const paths = {
  session: '/v1/ui/session',
  loadDomain: '/v1/load_domain',
  searchArtifacts: '/v1/search_artifacts',
  catalog: '/v1/catalog',
  domainArtifacts: '/v1/domain_artifacts',
  loadArtifact: '/v1/load_artifact',
  dependents: '/v1/dependents',
  overlap: '/v1/overlap',
  usage: '/v1/usage',
  layers: '/v1/layers',
  quota: '/v1/quota',
  attestations: '/v1/attestations',
  attestationCoverage: '/v1/attestation_coverage',
  artifactVersions: '/v1/artifact_versions',
  trustFloor: '/v1/layers/trust_floor',
} as const;

/** ApiError carries the §6.10 error envelope: the machine-readable code the
 * page branches on, the prose message, the retry signal, the optional
 * remediation hint, and the machine-readable details a code carries. A
 * surface that renders a refusal in the place the reader caused it reads the
 * details rather than parsing the message. */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly retryable: boolean;
  readonly suggestedAction: string;
  readonly details: Record<string, unknown>;

  constructor(
    status: number,
    code: string,
    message: string,
    retryable: boolean,
    suggestedAction: string,
    details: Record<string, unknown> = {},
  ) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.retryable = retryable;
    this.suggestedAction = suggestedAction;
    this.details = details;
  }

  /** label is what a surface prints where it states the refusal's code. It is
   * the §6.10 code wherever the response carried one, and the status alone
   * where it did not. The code is the machine-readable fact the page puts in
   * front of whoever has to act on the refusal, so a response carrying none
   * is reported by what it did carry. */
  get label(): string {
    return this.code === '' ? `HTTP ${this.status}` : this.code;
  }
}

/** identityRefusalCodes are the §6.10 codes the identity middleware answers a
 * read with when it could not verify the caller. A token past its exp returns
 * auth.token_expired, one failing signature, iss, or aud returns
 * auth.untrusted_token, and a runtime-signed token the registry holds no key
 * for returns auth.untrusted_runtime. */
const identityRefusalCodes: ReadonlySet<string> = new Set<string>([
  'auth.token_expired',
  'auth.untrusted_token',
  'auth.untrusted_runtime',
]);

/** isIdentityRefusal reports whether a failed read was refused because the
 * caller's identity could not be verified, which is the arm the catalog-scope
 * rule orders ahead of the scope arms. It reads the code rather than the
 * status: the registry answers 401 on refusals that verified the caller
 * perfectly well, auth.tenant_unknown among them, and the catalog-scope rule
 * leaves every other failure to the surface's own error state. */
export function isIdentityRefusal(err: unknown): boolean {
  return err instanceof ApiError && identityRefusalCodes.has(err.code);
}

interface ErrorEnvelope {
  code?: string;
  message?: string;
  retryable?: boolean;
  suggested_action?: string;
  details?: Record<string, unknown>;
}

// §13.2.1 puts a read-only marker on the registry's responses, so the page
// can present that state before a write is attempted rather than collecting
// one refusal per button press.
const readOnlyHeader = 'X-Podium-Read-Only';

// The middleware that sets the marker wraps the meta-tool mux alone. The
// layer endpoints, the posture read, and the authentication routes are mounted
// beside it and carry no marker on any mode, so a response from one of them
// reports nothing about the mode. Reading a missing header there as "the
// registry serves writes" would clear the banner on every panel read and leave
// the write controls live on a read-only registry.
const readOnlyMarked: ReadonlySet<string> = new Set<string>([
  paths.loadDomain,
  paths.domainArtifacts,
  paths.searchArtifacts,
  paths.loadArtifact,
  paths.dependents,
]);

type ReadOnlyListener = (readOnly: boolean) => void;

const readOnlyListeners = new Set<ReadOnlyListener>();

/** subscribeReadOnly registers a listener for the read-only marker and
 * returns the unsubscribe the caller runs when it goes away. */
export function subscribeReadOnly(listener: ReadOnlyListener): () => void {
  readOnlyListeners.add(listener);
  return () => {
    readOnlyListeners.delete(listener);
  };
}

// The marker middleware wraps the meta-tool mux from inside the identity
// verification and the tenant router, so a refusal from either is written
// before that middleware is entered and carries no marker whatever the mode
// is. A response that did not reach the middleware therefore reports nothing
// about the mode, and the marker is republished only from one that did.
function publishReadOnly(path: string, response: Response): void {
  if (!readOnlyMarked.has(path.split('?')[0]) || !response.ok) {
    return;
  }
  const readOnly = response.headers.get(readOnlyHeader) === 'true';
  for (const listener of readOnlyListeners) {
    listener(readOnly);
  }
}

/** unreachable is the ApiError a call that never reached the registry takes:
 * a rejected fetch, a connection dropped mid-response, a DNS failure, or a
 * page left open while the registry went away. The rejection carries a
 * JavaScript exception rather than a §6.10 envelope, and the exception's own
 * text names the browser's internal failure. Every surface renders a refusal
 * as a code and a sentence, so the transport failure is given the same
 * structure here rather than being passed to the surfaces as a bare
 * exception. It takes registry.unavailable, which is the code §6.10 defines
 * for a dependency that did not answer, and it is retryable because the
 * condition clears when the registry answers again. */
function unreachable(): ApiError {
  return new ApiError(
    0,
    'registry.unavailable',
    'The registry could not be reached from this browser.',
    true,
    'Check that the registry is running and that this page can still reach it, then try again.',
  );
}

/** webClient is the §7.2.2 client value the web UI sends on every registry
 * request. The registry counts a load the UI makes, such as opening an
 * artifact in the viewer, under this client rather than under `unknown`
 * (§8.7). The value is self-reported and decides nothing. */
const webClient = 'name=web';

/** withClient returns init with the web UI's X-Podium-Client header added to
 * the headers it already carries. A non-empty purpose rides in the header's
 * `purpose` member (§7.2.2). */
function withClient(init?: RequestInit, purpose: SearchPurpose = ''): RequestInit {
  const headers = new Headers(init?.headers);
  headers.set('X-Podium-Client', purpose === '' ? webClient : `${webClient}&purpose=${purpose}`);
  return { ...init, headers };
}

async function request<T>(path: string, init?: RequestInit, purpose: SearchPurpose = ''): Promise<T> {
  let response: Response;
  let text: string;
  try {
    response = await fetch(path, withClient(init, purpose));
    publishReadOnly(path, response);
    text = await response.text();
  } catch {
    throw unreachable();
  }
  if (!response.ok) {
    throw errorFrom(response.status, text);
  }
  return (text === '' ? {} : JSON.parse(text)) as T;
}

/** statusRetryable says whether a refusal that carried no §6.10 envelope
 * clears on its own. The envelope's own signal is the authority wherever the
 * registry wrote one, and a refusal carrying none was written by something
 * else in the path: §13.10 supports serving the registry behind a gateway,
 * and a gateway, a proxy, or a load balancer refuses with a status and a page
 * of its own. The status is then the only evidence about the condition. A
 * server-side status, a timed-out request, and a throttled one all clear
 * without the reader changing anything, and every other status reports a
 * decision that a retry repeats. */
function statusRetryable(status: number): boolean {
  return status >= 500 || status === 408 || status === 429;
}

/** errorFrom reads the §6.10 envelope off a refused response. A response that
 * carries no envelope, or a JSON body carrying no code, is not given one: the
 * error takes an empty code, which every surface prints as the status through
 * ApiError.label. Naming registry.unavailable there reported a gateway's 403
 * as the registry being unreachable and a gateway's 503 as permanent, and the
 * code is the part an operator acts on. */
function errorFrom(status: number, body: string): ApiError {
  let envelope: ErrorEnvelope = {};
  try {
    const parsed: unknown = JSON.parse(body);
    // A body that parses to a non-object (`null`, a number, a string) is no
    // more an envelope than one that does not parse at all.
    if (typeof parsed === 'object' && parsed !== null) {
      envelope = parsed as ErrorEnvelope;
    }
  } catch {
    // A response that is not the §6.10 envelope carries no code, and the
    // page falls back to the status alone rather than showing raw bytes.
  }
  if (envelope.code === undefined) {
    return new ApiError(
      status,
      '',
      envelope.message ?? `The request was answered with HTTP ${status} and no error code.`,
      envelope.retryable ?? statusRetryable(status),
      envelope.suggested_action ?? '',
      envelope.details ?? {},
    );
  }
  return new ApiError(
    status,
    envelope.code,
    envelope.message ?? `The registry answered ${status}.`,
    envelope.retryable ?? false,
    envelope.suggested_action ?? '',
    envelope.details ?? {},
  );
}

function query(params: Record<string, string | number | undefined>): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') {
      search.set(key, String(value));
    }
  }
  const encoded = search.toString();
  return encoded === '' ? '' : `?${encoded}`;
}

/** DomainDescriptor is one subdomain entry. It nests, because load_domain
 * expands more than one level. */
export interface DomainDescriptor {
  path: string;
  name: string;
  description?: string;
  keywords?: string[];
  subdomains?: DomainDescriptor[];
}

/** ArtifactDescriptor is one catalog entry. The domain browser and the
 * search surface receive the same structure, so one row renders both. */
export interface ArtifactDescriptor {
  id: string;
  type: string;
  version?: string;
  description?: string;
  tags?: string[];
  score?: number;
  sensitivity?: string;
  folded_from?: string;
  source?: string;
  summary?: string;
  /** attestation_outcome is the §7.2 outcome the registry serves for the
   * latest version, on a search result and on a `load_domain` notable entry,
   * and absent for `not_evaluated`. A row draws it and verifies nothing. */
  attestation_outcome?: AttestationOutcome;
  /** layer is the reader's serving layer of the artifact on a search result
   * and on a `load_domain` notable entry (§4.6 *Same-ID copies*), and absent
   * on a row that an earlier release stored with no layer. */
  layer?: string;
}

export interface LoadDomainResponse {
  path: string;
  description?: string;
  keywords?: string[];
  subdomains: DomainDescriptor[];
  notable: ArtifactDescriptor[];
  note?: string;
}

export interface SearchResponse {
  query?: string;
  total_matched: number;
  results?: ArtifactDescriptor[];
}

export interface LargeResourceLink {
  presigned_url: string;
  content_hash: string;
  size: number;
  content_type?: string;
}

export interface LoadArtifactResponse {
  id: string;
  type: string;
  version: string;
  content_hash: string;
  manifest_body: string;
  frontmatter: string;
  skill_raw?: string;
  /** layer is the layer whose copy the response serves: the reader's serving
   * layer on a read that names no layer, and the named layer on one that
   * names it. */
  layer?: string;
  /** overrides lists the visible layers below the serving one that hold the
   * ID, highest first (§4.6 *Same-ID copies*). It is absent when there are
   * none and on every read that names a layer (§7.2). */
  overrides?: string[];
  sensitivity?: string;
  resources?: Record<string, string>;
  resources_base64?: boolean;
  large_resources?: Record<string, LargeResourceLink>;
  manifest_body_url?: LargeResourceLink;
  /** delivery_hash and delivery_signature are the §4.7.10 attestation of the
   * record this response delivers. */
  delivery_hash?: string;
  delivery_signature?: string;
  /** deprecated, replaced_by, and deprecation_warning carry the §4.7.4
   * lifecycle signal. The registry keeps serving a deprecated artifact and
   * reports the §4.7.4 state for the served row alongside the bytes, so the
   * viewer reads these rather than the frontmatter pair of the same names.
   * replaced_by is an artifact identifier, which the viewer links to. */
  deprecated?: boolean;
  replaced_by?: string;
  deprecation_warning?: string;
  /** package_digest is the §4.7.6 package digest the registry stores for the
   * served version, absent when it stores none. */
  package_digest?: string;
  /** attestations and attestation_outcome are the §7.2 attestation members:
   * the links of the served version, absent when it has none, and the
   * outcome the registry serves for it, absent for `not_evaluated`. Both are
   * the registry's assertion. The UI renders them and verifies nothing, so a
   * reader who has to check them runs `podium verify` (§13.10). */
  attestations?: AttestationReference[];
  attestation_outcome?: AttestationOutcome;
}

/** AttestationSigner is the signer of a `verified` link: the Sigstore
 * instance under which its bundle verified and the issuer and identity of its
 * certificate. A key-signed bundle carries an empty instance and issuer and
 * the key's identifier as the identity (§7.2). */
export interface AttestationSigner {
  instance: string;
  issuer: string;
  identity: string;
}

/** AttestationReference is one element of the §7.2 `attestations` member.
 * `verdict` is `verified` or `unverified`, and `signer` and `attested_at`
 * arrive on a `verified` link alone. */
export interface AttestationReference {
  digest: string;
  predicate_type: string;
  verdict: string;
  signer?: AttestationSigner;
  attested_at?: string;
}

/** AttestationFailure is the failure of a `failed` outcome: the §6.10 code,
 * the scope (`layer` or `artifact`), the constraint where the code carries
 * one, and, for the scope `artifact`, the position of the failed requirement
 * in the layer's `trust_requirements`, counted from zero (§4.7.11). */
export interface AttestationFailure {
  code: string;
  scope: string;
  constraint?: string;
  requirement?: number;
}

/** AttestationOutcome is the §7.2 `attestation_outcome` member. `outcome` is
 * `verified` or `failed`, and `evaluated_at` is the time of the evaluation
 * that produced the stored outcome. */
export interface AttestationOutcome {
  outcome: string;
  failure?: AttestationFailure;
  evaluated_at?: string;
}

/** VersionEntry is one element of the §7.3.6 version list. `deprecated` and
 * `attestation_outcome` are absent where the version is not deprecated and
 * where its outcome is `not_evaluated`. */
export interface VersionEntry {
  version: string;
  ingested_at: string;
  deprecated?: boolean;
  attestation_outcome?: AttestationOutcome;
}

/** VersionList is one page of the §7.3.6 version list of a copy. `latest` is
 * the version a load naming no version serves, whatever the query and the
 * page hold, and `version_count` counts the versions that match the request
 * across every page. */
export interface VersionList {
  id: string;
  layer?: string;
  latest: string;
  version_count: number;
  versions: VersionEntry[];
  next_cursor: string | null;
}

/** VersionListQuery is a version list request. `layer` is the raw ID of the
 * layer whose copy to list, and an absent one lists the copy of the caller's
 * serving layer. */
export interface VersionListQuery {
  id: string;
  layer?: string;
  query?: string;
  cursor?: string;
  limit?: number;
  /** signal aborts the read, which a search for text the reader has since
   * changed no longer needs. */
  signal?: AbortSignal;
}

/** artifactVersions reads one page of the §7.3.6 version list. The read loads
 * no artifact, so §8.7 counts nothing for it. */
export async function artifactVersions(params: VersionListQuery): Promise<VersionList> {
  const body = await request<Partial<VersionList>>(
    paths.artifactVersions +
      query({ id: params.id, layer: params.layer, query: params.query, cursor: params.cursor, limit: params.limit }),
    params.signal === undefined ? undefined : { signal: params.signal },
  );
  return {
    id: body.id ?? params.id,
    layer: body.layer,
    latest: body.latest ?? '',
    version_count: body.version_count ?? 0,
    versions: body.versions ?? [],
    next_cursor: body.next_cursor ?? null,
  };
}

/** DependencyEdge is one graph edge served by the dependents endpoint. */
export interface DependencyEdge {
  from: string;
  to: string;
  kind: string;
}

/** LayerRecord is the §7.3.1 layer object every layer response carries. Its
 * member names are lower snake_case under the §7.2.1 control-plane
 * conventions, and they are the names the send paths already use. */
export interface LayerRecord {
  id: string;
  source_type: string;
  repo?: string;
  ref?: string;
  root?: string;
  local_path?: string;
  order: number;
  user_defined?: boolean;
  owner?: string;
  public?: boolean;
  organization?: boolean;
  groups?: string[] | null;
  users?: string[] | null;
  git_provider?: string;
  force_push_policy?: string;
  last_ingested_at?: string;
  last_ingested_ref?: string;
  /** deleted_at is when the layer was unregistered. It is set on the records
   * the deleted read returns and null on every other layer, and the recovery
   * surface derives the erase date from it. The member carries no omitempty
   * tag, so an active layer marshals it as null rather than omitting it. */
  deleted_at?: string | null;
  /** repo_credential reports whether a credential is stored for the layer's
   * repository, and it carries no part of that credential. The registry
   * carries it on a layer whose update takes the credential members and omits
   * it on every other layer, and a 0.6.0 replica's response omits it on every
   * layer. It is true while a credential is stored (§7.3.1). */
  repo_credential?: boolean;
  /** invalid_id is true on a layer an earlier release stored under an ID the
   * §4.6 layer ID rule refuses, and omitted on every other layer. The
   * registry serves nothing from such a layer and admits its unregister
   * alone (§7.3.1). */
  invalid_id?: boolean;
  /** trust_mode, trust_requirements, trust_require_types, and
   * trust_layer_root are the §4.7.11 trust policy, carried on every layer.
   * An empty trust_mode resolves to the stricter of the tenant trust floor
   * and PODIUM_LAYER_TRUST_DEFAULT, which no layer read reports. The two
   * lists are null on a layer that holds none. */
  trust_mode?: string;
  trust_requirements?: TrustRequirement[] | null;
  trust_require_types?: string[] | null;
  trust_layer_root?: string;
  /** The read-only §4.7.11 attestation record. Each member is omitted while
   * it holds no value. attestation_status is `ok` or the §6.10 code of the
   * last cycle's failure, and attestation_details is that failure's details
   * object, whose `constraint` keys the next step `podium layer show` prints. */
  attestation_mark?: string;
  attested_commit?: string;
  attestation_status?: string;
  attestation_details?: Record<string, unknown> | null;
  attestation_dropped?: number;
  attestation_checked_at?: string;
  /** The read-only members of a layer that --layer-path bootstraps: whether
   * its visibility was last set from a declaration or from the deployment
   * default, and a directory visibility that waits for a cycle that passes
   * the layer step (§4.7.11). Both are omitted on every other layer. */
  visibility_source?: string;
  visibility_pending?: LayerVisibility | null;
}

/** LayerVisibility is the four visibility members of a layer, as
 * visibility_pending carries them. */
export interface LayerVisibility {
  public?: boolean;
  organization?: boolean;
  groups?: string[] | null;
  users?: string[] | null;
}

/** TrustRequirement is one requirement of a §4.7.11 trust policy. A policy
 * with one requirement treats it as the covering requirement, and a policy
 * with several marks the covering one with covers_layer. The registry
 * stores a signer's derived source binding, so the members are the ones it
 * applies. */
export interface TrustRequirement {
  signers?: TrustSigner[] | null;
  predicate_type?: string;
  covers_layer?: boolean;
  optional?: boolean;
}

/** TrustSigner is a signer of a requirement: an OIDC issuer and a
 * certificate identity with their source binding, or, for a key-based
 * signer, the public key alone (§4.7.11). */
export interface TrustSigner {
  issuer?: string;
  identity?: string;
  source_repository?: string;
  source_repository_owner?: string;
  source_repository_id?: string;
  source_repository_owner_id?: string;
  any_source?: boolean;
  source_repository_ref?: string;
  any_ref?: boolean;
  instance?: string;
  public_key?: string;
}

/** IngestSummary is the §7.3.1 reingest result. The registry runs the whole
 * pipeline inside the request, so this is what the panel presents once the
 * request returns. */
export interface IngestSummary {
  layer?: string;
  accepted?: number;
  idempotent?: number;
  lint_failures?: number;
  conflicts?: IngestConflict[];
  rejected?: IngestRejection[];
  advisories?: IngestAdvisory[];
  artifacts?: IngestedArtifact[];
  /** queued marks the arm a registry with no ingest runner wired answers
   * with: the request is recorded and there is no summary to read. */
  queued?: string;
  /** superseded is true when a later ingest of the layer, or a write that
   * changed the layer, took its claim and this one stopped, removing nothing
   * and recording no reference (§7.3.1). */
  superseded?: boolean;
}

/** IngestedArtifact is one (artifact_id, version) pair the snapshot left in
 * the layer. The list covers both counts the report presents, so `status`
 * says whether the pair was newly accepted or matched what was already
 * stored. */
export interface IngestedArtifact {
  id: string;
  version: string;
  status?: string;
}

export interface IngestConflict {
  artifact_id: string;
  version: string;
  old_hash?: string;
  new_hash?: string;
  code: string;
  /** True when a removed version holds the (id, version), which only the
   * layer that contributed it serves again until the purge, whatever the
   * new content hash is. Absent otherwise. */
  removed?: boolean;
}

export interface IngestRejection {
  artifact_id: string;
  code: string;
  reason: string;
  /** details is carried where the rule that dropped the artifact defines
   * one, which includes the §4.7.11 artifact step: an attestation drop
   * carries the details of the requirement it failed. */
  details?: Record<string, unknown>;
}

export interface IngestAdvisory {
  artifact_id: string;
  code: string;
  severity: string;
  message: string;
}

/** SearchFilters are the filters §13.10 fixes for the UI: the ones the SDK
 * and the CLI carry. */
export interface SearchFilters {
  query: string;
  type: string;
  scope: string;
  tags: string[];
}

interface DomainRead {
  body: Promise<LoadDomainResponse>;
}

/** domainReads holds the `load_domain` answers issued for the route the reader
 * is on, keyed by the URL they were issued against. Two independent parts of
 * the shell read the same level of the §4.2 hierarchy on a domain route: the
 * panel reads the domain it renders, and the sidebar tree reads that same
 * node's level when the eager tree read did not carry it. The tree's read is
 * issued once the root read resolves, which is after the panel's request has
 * left, so sharing only what is still in flight would still cost two round
 * trips. The map is dropped whenever the reader enters a route and whenever a
 * write moves the catalog, so it never answers for a page the registry has
 * since changed under. */
const domainReads = new Map<string, DomainRead>();

/** invalidateDomainReads drops every held `load_domain` answer. The shell runs
 * it on entering a route and on a layer write, and the test suite runs it
 * between cases because the map outlives a render. */
export function invalidateDomainReads(): void {
  domainReads.clear();
}

export function loadDomain(path: string, depth?: number): Promise<LoadDomainResponse> {
  const url = paths.loadDomain + query({ path, depth });
  const held = domainReads.get(url);
  if (held !== undefined) {
    return held.body;
  }
  const body = request<LoadDomainResponse>(url);
  domainReads.set(url, { body });
  // A failed read is not held: the surfaces offer a retry of it, and a held
  // failure would answer that retry without reaching the registry.
  void body.catch(() => {
    if (domainReads.get(url)?.body === body) {
      domainReads.delete(url);
    }
  });
  return body;
}

/** SearchPurpose is the `purpose` member a search sends in its
 * X-Podium-Client header. `preview` marks a search run before the reader
 * submits a query, which the registry answers as any search and counts no
 * usage search hit for, so one submitted query counts its hits once. The
 * empty value sends none.
 *
 * Spec: §7.2.2, §8.7 */
export type SearchPurpose = '' | 'preview';

/** searchArtifacts runs a search. `attestationOutcome` is the §7.2 filter,
 * which the registry applies before ranking and the result cut, so
 * `total_matched` counts only the artifacts that pass it; an empty value
 * sends no filter. `purpose` is the §8.7 purpose the search carries.
 *
 * Spec: §7.2 (Attestation outcome filter), §8.7, §13.10 */
export function searchArtifacts(
  filters: SearchFilters,
  topK?: number,
  attestationOutcome = '',
  purpose: SearchPurpose = '',
): Promise<SearchResponse> {
  return request<SearchResponse>(
    paths.searchArtifacts +
      query({
        query: filters.query,
        type: filters.type,
        scope: filters.scope,
        tags: filters.tags.join(','),
        top_k: topK,
        attestation_outcome: attestationOutcome,
      }),
    undefined,
    purpose,
  );
}

/** DomainListingSort is a sort key of the §7.3.6 domain listing. */
export type DomainListingSort = 'id' | 'domain' | 'type' | 'version' | 'loads' | 'description';

/** DomainListingEntry is one artifact of a §7.3.6 domain listing: the latest
 * version of the reader's serving copy. `domain` is the requested path in a
 * listing of the direct set and the domain that holds the artifact in a
 * listing of the subtree set. */
export interface DomainListingEntry {
  id: string;
  name?: string;
  type: string;
  version: string;
  layer?: string;
  description: string;
  tags: string[];
  domain: string;
  featured?: boolean;
  folded_from?: string;
  deprecated?: boolean;
  attestation_outcome?: AttestationOutcome;
}

/** DomainListing is the GET /v1/domain_artifacts response. */
export interface DomainListing {
  path: string;
  include_subdomains: boolean;
  direct_count: number;
  subtree_count: number;
  matched: number;
  artifacts: DomainListingEntry[];
  next_cursor: string | null;
}

/** DomainListingQuery holds the listing's parameters. */
export interface DomainListingQuery {
  path: string;
  include_subdomains: boolean;
  query?: string;
  sort?: DomainListingSort;
  order?: 'asc' | 'desc';
  limit?: number;
  cursor?: string;
}

/** domainListing reads the §7.3.6 domain listing with the caller's identity,
 * as an SDK would: every artifact of the domain the caller can see, as the
 * direct set or the subtree set, one page at a time.
 *
 * Spec: §7.3.6 (Domain listing), §13.10 */
export async function domainListing(params: DomainListingQuery): Promise<DomainListing> {
  const body = await request<Partial<DomainListing>>(
    paths.domainArtifacts +
      query({
        path: params.path,
        include_subdomains: params.include_subdomains ? 'true' : 'false',
        query: params.query,
        sort: params.sort,
        order: params.order,
        limit: params.limit,
        cursor: params.cursor,
      }),
  );
  return {
    path: body.path ?? params.path,
    include_subdomains: body.include_subdomains ?? params.include_subdomains,
    direct_count: body.direct_count ?? 0,
    subtree_count: body.subtree_count ?? 0,
    matched: body.matched ?? 0,
    artifacts: (body.artifacts ?? []).map((a) => ({ ...a, tags: a.tags ?? [] })),
    next_cursor: body.next_cursor ?? null,
  };
}

/** catalogArtifactIDs reads the §4.5.2 catalog under a scope: the canonical ID
 * of every artifact the caller can see below it, in one response the registry
 * does not truncate. It is how a listing states an artifact count per child
 * without a scoped search behind every entry, because `load_domain` reports
 * the subtree and no count. */
export async function catalogArtifactIDs(scope: string): Promise<string[]> {
  const body = await request<{ ids?: string[] | null }>(paths.catalog + query({ scope }));
  return body.ids ?? [];
}

/** loadArtifact reads an artifact, at the version named or the latest one,
 * in the copy of the layer named or of the reader's serving layer. The layer
 * goes in the `layer` parameter as its raw ID in ordinary query encoding,
 * which is not the layer-ref form an address writes. The read sends no
 * `session_id`, so a read that names no layer serves the copy the reader is
 * served now (§4.6 *Same-ID copies*).
 *
 * Spec: §7.2 (Load request), §13.10 */
export function loadArtifact(id: string, version?: string, layer?: string): Promise<LoadArtifactResponse> {
  return request<LoadArtifactResponse>(paths.loadArtifact + query({ id, version, layer }));
}

/** loadAttestation reads one stored bundle through the §7.3.5 bundle read
 * and returns its bytes. The read goes through the same request path as every
 * other read of the page, so it carries the caller's identity exactly as the
 * artifact read beside it did, and the registry answers a caller who sees no
 * version linking the bundle as it answers a digest it does not store. The
 * response holds the bundle in base64, which is decoded here so the caller
 * saves the bytes the registry verified rather than the envelope around
 * them. */
export async function loadAttestation(digest: string): Promise<Uint8Array<ArrayBuffer>> {
  const body = await request<{ bundle?: string }>(`${paths.attestations}/${encodeURIComponent(digest)}`);
  const binary = atob(body.bundle ?? '');
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }
  return bytes;
}

export async function dependentsOf(id: string): Promise<DependencyEdge[]> {
  const body = await request<{ edges?: DependencyEdge[] }>(paths.dependents + query({ id }));
  return body.edges ?? [];
}

/** OverlapArtifact names one artifact of the §7.3.1 catalog overlap report:
 * its identifier, its description as the description checks read it, its
 * type, and the layer serving its current version. A diagnostic and each of
 * its peers carry it, so the similarity surface names an artifact without
 * loading it. */
export interface OverlapArtifact {
  artifact_id: string;
  description: string;
  type: string;
  layer: string;
}

/** OverlapPeer is one peer of an overlap diagnostic. similarity is the score
 * of the check that produced the diagnostic, and computed_at is carried by a
 * `lint.semantic_overlap` peer alone. */
export interface OverlapPeer extends OverlapArtifact {
  similarity: number;
  computed_at?: string;
}

/** OverlapDiagnostic is one diagnostic of the report. peers is set on the two
 * overlap codes and absent on `lint.thin_description`. */
export interface OverlapDiagnostic extends OverlapArtifact {
  code: string;
  severity: string;
  message: string;
  peers?: OverlapPeer[];
}

/** OverlapReport is the GET /v1/overlap response. The semantic state's
 * threshold, model, and counts are null when the check is off. */
export interface OverlapReport {
  semantic_overlap: {
    state: string;
    threshold: number | null;
    model: string | null;
    computed: number | null;
    total: number | null;
  };
  diagnostics: OverlapDiagnostic[];
  counts: { error: number; warning: number; info: number };
}

/** OverlapQuery holds the report's optional parameters. An absent threshold
 * leaves the registry's configured one in force, an absent artifact reads the
 * whole catalog the caller can see, and an absent layer reads the copy that
 * serves the caller. */
export interface OverlapQuery {
  threshold?: number;
  artifact?: string;
  /** layer, sent only with `artifact`, reads the overlap of that layer's
   * copy of the artifact in place of the copy that serves the caller. */
  layer?: string;
}

/** overlapReport reads the §7.3.1 catalog overlap report with the caller's
 * identity, as an SDK would. The registry answers an artifact the caller
 * cannot see with the same empty report as one that overlaps nothing, and
 * the client passes that answer on unchanged.
 *
 * Spec: §7.3.1, §13.10 */
export async function overlapReport(params: OverlapQuery = {}): Promise<OverlapReport> {
  const body = await request<Partial<OverlapReport>>(
    paths.overlap +
      query({
        // The parameter is sent at the two decimals the control steps in, so
        // a value carried through floating-point arithmetic does not reach
        // the registry as 0.8500000000000001.
        threshold: params.threshold === undefined ? undefined : params.threshold.toFixed(2),
        artifact: params.artifact,
        layer: params.artifact === undefined ? undefined : params.layer,
      }),
  );
  return {
    semantic_overlap: body.semantic_overlap ?? { state: 'off', threshold: null, model: null, computed: null, total: null },
    diagnostics: body.diagnostics ?? [],
    counts: body.counts ?? { error: 0, warning: 0, info: 0 },
  };
}

/** UsageCounts is the three §8.7 counters. */
export interface UsageCounts {
  loads: number;
  syncs: number;
  search_hits: number;
}

/** UsagePeriod is one period of a series: the counts of the UTC days from
 * start to end, both included. */
export interface UsagePeriod extends UsageCounts {
  start: string;
  end: string;
}

/** UsageTotals is a total with its breakdowns by client and by harness,
 * which map each name with a non-zero count to its counts, and the series a
 * granularity other than none adds. */
export interface UsageTotals extends UsageCounts {
  by_client: Record<string, UsageCounts>;
  by_harness: Record<string, UsageCounts>;
  series?: UsagePeriod[];
}

export interface UsageLayer extends UsageTotals {
  layer: string;
}

export interface UsageArtifact extends UsageTotals {
  artifact_id: string;
  type: string;
  layer: string;
  last_loaded: string | null;
  last_synced: string | null;
}

/** UsageReport is the /v1/usage response. granularity is the one the series
 * use, which a long window makes coarser than the one requested, and
 * artifacts is one page of a list artifact_count long that next_cursor
 * continues. */
export interface UsageReport {
  days: number;
  from: string;
  to: string;
  granularity: string;
  totals: UsageTotals;
  layers: UsageLayer[];
  artifacts: UsageArtifact[];
  artifact_count: number;
  next_cursor: string | null;
}

/** UsageQuery holds the report's parameters, every one optional. */
export interface UsageQuery {
  days?: number;
  from?: string;
  to?: string;
  granularity?: 'none' | 'day' | 'week' | 'month';
  layers?: string[];
  artifacts?: string[];
  /** copy_layer, sent with exactly one artifact and without layers, counts
   * the uses of that layer's copy of the artifact alone (§8.7). */
  copy_layer?: string;
  types?: string[];
  query?: string;
  sort?: 'loads' | 'syncs' | 'search_hits' | 'last_loaded';
  order?: 'desc' | 'asc';
  limit?: number;
  cursor?: string;
}

/** usageReport reads the §8.7 usage report with the caller's identity, as an
 * SDK would. It sends the POST form, which takes the same parameters as the
 * GET form in a body, because a list page names up to 500 artifacts and a
 * query string carrying them overruns what a gateway accepts. The POST is a
 * read, and a same-origin request carries the evidence the browser-origin
 * gate admits. A hidden or unknown artifact is answered as one with no counts,
 * and the client passes that answer on unchanged.
 *
 * Spec: §8.7, §13.10 */
export async function usageReport(params: UsageQuery = {}): Promise<UsageReport> {
  const body = await request<Partial<UsageReport>>(paths.usage, {
    ...write,
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(params),
  });
  const totals = body.totals ?? { loads: 0, syncs: 0, search_hits: 0, by_client: {}, by_harness: {} };
  return {
    days: body.days ?? 0,
    from: body.from ?? '',
    to: body.to ?? '',
    granularity: body.granularity ?? 'none',
    totals: { ...totals, by_client: totals.by_client ?? {}, by_harness: totals.by_harness ?? {} },
    layers: body.layers ?? [],
    artifacts: body.artifacts ?? [],
    artifact_count: body.artifact_count ?? 0,
    next_cursor: body.next_cursor ?? null,
  };
}

/** CoverageCounts counts artifacts by the attestation outcome the registry
 * serves for their latest version. The three outcomes sum to `artifacts`. */
export interface CoverageCounts {
  artifacts: number;
  verified: number;
  failed: number;
  not_evaluated: number;
}

/** CoverageTotals is a set of counts with the counts of each type. */
export interface CoverageTotals extends CoverageCounts {
  by_type: Record<string, CoverageCounts>;
}

/** FailedArtifact is an artifact whose latest version the registry serves as
 * failed, with the failure it serves. */
export interface FailedArtifact {
  id: string;
  type: string;
  version: string;
  failure?: AttestationFailure;
}

/** LayerCoverage is one layer of the coverage report. `failed_artifacts` is
 * in ascending order of ID. */
export interface LayerCoverage extends CoverageTotals {
  layer: string;
  failed_artifacts: FailedArtifact[];
}

/** AttestationCoverage is the /v1/attestation_coverage response. `layers`
 * holds each layer of the caller's effective view in precedence order. */
export interface AttestationCoverage {
  totals: CoverageTotals;
  layers: LayerCoverage[];
}

/** coverageTotals fills the members a response left out, so a surface reads
 * zero rather than undefined. */
function coverageTotals(body: Partial<CoverageTotals> | undefined): CoverageTotals {
  return {
    artifacts: body?.artifacts ?? 0,
    verified: body?.verified ?? 0,
    failed: body?.failed ?? 0,
    not_evaluated: body?.not_evaluated ?? 0,
    by_type: body?.by_type ?? {},
  };
}

/** attestationCoverage reads the §7.3.5 coverage report with the caller's
 * identity, so every count covers only the artifacts the caller can see.
 *
 * Spec: §7.3.5 (Attestation coverage), §13.10 */
export async function attestationCoverage(): Promise<AttestationCoverage> {
  const body = await request<{ totals?: Partial<CoverageTotals>; layers?: Partial<LayerCoverage>[] | null }>(
    paths.attestationCoverage,
  );
  return {
    totals: coverageTotals(body.totals),
    layers: (body.layers ?? []).map((entry) => ({
      ...coverageTotals(entry),
      layer: entry.layer ?? '',
      failed_artifacts: entry.failed_artifacts ?? [],
    })),
  };
}

export async function listLayers(): Promise<LayerRecord[]> {
  const body = await request<{ layers?: LayerRecord[] | null }>(paths.layers);
  return body.layers ?? [];
}

/** TrustFloorSigner is one entry of the §4.7.11 tenant trust floor's signer
 * list. The registry omits each member the entry does not name, and an entry
 * with no instance names the public-good instance. */
export interface TrustFloorSigner {
  issuer?: string;
  instance?: string;
  source_repository_owner?: string;
  source_repository_owner_id?: string;
  source_repository_ref?: string;
  identity?: string;
}

/** FloorReason is one case of a layer policy that the floor makes invalid.
 * `constraint` is the `details.constraint` a refused cycle carries for the
 * case, and the other members are present only on the cases that name them.
 * `requirement` and `signer` are positions counted from zero. */
export interface FloorReason {
  constraint: string;
  trust_mode?: string;
  type?: string;
  requirement?: number;
  signer?: number;
}

/** FloorInvalidLayer is one entry of `layers_invalid_under_floor`. */
export interface FloorInvalidLayer {
  id: string;
  /** declared is true for a layer declared in registry.yaml, whose policy is
   * changed in its declaration and applied at the next start. */
  declared: boolean;
  reasons: FloorReason[];
}

/** TrustFloorRead is the §7.3.1 trust floor read with its empty members
 * filled: the registry reports an empty mode as "" and an empty list as
 * null, and the page reads both as empty. */
export interface TrustFloorRead {
  /** source is `tenant` on a multi-tenant registry and `deployment` on a
   * single-tenant one. */
  source: string;
  mode: string;
  requireTypes: string[];
  signers: TrustFloorSigner[];
  invalidLayers: FloorInvalidLayer[];
}

/** readTrustFloor reads the tenant trust floor and the layers whose policy it
 * makes invalid, with the caller's identity. It admits the caller the posture
 * read's manage_any_layer reports, and the registry refuses every other one.
 *
 * Spec: §7.3.1 (Trust floor read), §13.10 */
export async function readTrustFloor(): Promise<TrustFloorRead> {
  const body = await request<{
    source?: string;
    trust_floor_mode?: string;
    trust_floor_require_types?: string[] | null;
    trust_floor_signers?: TrustFloorSigner[] | null;
    layers_invalid_under_floor?: Partial<FloorInvalidLayer>[] | null;
  }>(paths.trustFloor);
  return {
    source: body.source ?? '',
    mode: body.trust_floor_mode ?? '',
    requireTypes: body.trust_floor_require_types ?? [],
    signers: body.trust_floor_signers ?? [],
    invalidLayers: (body.layers_invalid_under_floor ?? []).map((entry) => ({
      id: entry.id ?? '',
      declared: entry.declared === true,
      reasons: entry.reasons ?? [],
    })),
  };
}

// Every write below is state-changing, so the §6.3.4 browser-origin gate
// reads it. The gate reads the browser's own Sec-Fetch-Site and Origin
// headers, so a same-origin request from this page carries the evidence the
// gate admits without a header of its own, and the session cookie travels
// with it because the request is same-origin.
const write: RequestInit = { credentials: 'same-origin' };

/** LayerRegistration is the register request body. user_defined chooses the
 * layer class, which decides both the authorization the §7.3.1 layer-write
 * rule applies to every later write and whether the registry reads the
 * visibility axes: it fixes a user-defined layer's visibility to the
 * registrant, and §7.3.1 refuses a registration that asserts an admin-only
 * field on a caller the admin arm does not admit with `403 auth.forbidden`
 * carrying `details.constraint: "admin_only_fields"`, so the axes are sent on
 * the admin-defined class alone. */
export interface LayerRegistration {
  id: string;
  source_type: string;
  repo?: string;
  ref?: string;
  root?: string;
  local_path?: string;
  user_defined?: boolean;
  public?: boolean;
  organization?: boolean;
  groups?: string[];
  users?: string[];
  /** repo_username and repo_token set the credential a git layer's http or
   * https repository is fetched with. Both are write-only: no layer object
   * reports either value (§7.3.1). */
  repo_username?: string;
  repo_token?: string;
  /** trust_mode, trust_requirements, and trust_require_types set the
   * §4.7.11 trust policy. The registration dialog carries each one only
   * where the reader set it, so an unset mode stays empty and resolves to the
   * default (§13.10). */
  trust_mode?: string;
  trust_requirements?: TrustRequirement[];
  trust_require_types?: string[];
}

/** LayerSecretResult carries the one-time credential. A git source returns a
 * webhook URL and an HMAC secret on registration and on a secret rotation,
 * and those two responses are the only places the secret is returned. A
 * local-path source returns neither, and so does an update that requests no
 * rotation. */
export interface LayerSecretResult {
  layer: LayerRecord;
  webhook_url?: string;
  webhook_secret?: string;
  /** warnings carries the §7.3.1 unapplied-visibility warning: on a registry
   * that verifies no caller, a layer that is not public is visible to every
   * caller. The registry omits the member when there is none. */
  warnings?: string[];
}

export function registerLayer(body: LayerRegistration): Promise<LayerSecretResult> {
  return request<LayerSecretResult>(paths.layers, {
    ...write,
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(body),
  });
}

/** LayerUpdate is the partial patch the update endpoint honours. A field the
 * patch omits keeps its prior value, and the identifying fields (the tenant,
 * the layer ID, and the source type) are immutable. The visibility axes are
 * applied on an admin-defined layer: §4.6 fixes a user-defined layer's
 * visibility at registration, and §7.3.1 refuses a patch that asserts `owner`,
 * `public`, `organization`, `groups`, or `users` against a stored user-defined
 * layer with `400 registry.invalid_argument` carrying
 * `details.constraint: "immutable_visibility"`, which is why the form
 * withholds them on that class. A visibility member the patch carries is
 * applied and one it omits keeps its stored value, so `public: false` and an
 * empty `groups` withdraw. It is the same patch the CLI drives. */
export interface LayerUpdate {
  ref?: string;
  root?: string;
  local_path?: string;
  force_push_policy?: string;
  rotate_webhook_secret?: boolean;
  public?: boolean;
  organization?: boolean;
  groups?: string[];
  users?: string[];
  /** repo_username and repo_token replace the stored credential, and
   * clear_repo_credential removes it. The members are write-only: no layer
   * object reports either value. An omitted repo_username keeps the stored
   * username, so a patch carrying repo_token alone rotates the token
   * (§7.3.1). */
  repo_username?: string;
  repo_token?: string;
  clear_repo_credential?: boolean;
  /** The trust policy members are applied by presence: a member the patch
   * carries replaces the stored value, an empty list removes it, and an
   * omitted member keeps it. A patch that carries one is checked against the
   * tenant trust floor, so the update dialog carries only the members the
   * reader changed. expected_trust_requirements names the requirements the
   * dialog opened on, and the registry refuses the update when the layer no
   * longer stores them (§7.3.1). */
  trust_mode?: string;
  trust_requirements?: TrustRequirement[];
  trust_require_types?: string[];
  expected_trust_requirements?: TrustRequirement[];
}

/** updateLayer patches one layer. A rotation returns the fresh HMAC secret
 * once, on the same terms as registration, so the result carries the same
 * one-time credential fields. */
export function updateLayer(id: string, patch: LayerUpdate): Promise<LayerSecretResult> {
  return request<LayerSecretResult>(`${paths.layers}/update${query({ id })}`, {
    ...write,
    method: 'PUT',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(patch),
  });
}

/** reorderLayers re-sequences the layers it names. The endpoint assigns each
 * named layer an absolute order value taken from its position in the array
 * rather than swapping two stored values, so the array is the resulting order
 * of the whole class block rather than a single move. The composition order
 * decides which layer's copy of an artifact ID a caller is served and the
 * order of `DOMAIN.md` merging (§4.6), and a request that named a subset would leave the rows it omitted holding order values
 * that tie or invert against the ones it rewrote. Each layer in the array is
 * authorized on its own under the §7.3.1 layer-write rule. */
export function reorderLayers(order: string[]): Promise<unknown> {
  return request<unknown>(`${paths.layers}/reorder`, {
    ...write,
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ order }),
  });
}

/** LayerRestoreResult is the restore response: the restored layer's ID and,
 * on a registry that verifies no caller, the §7.3.1 unapplied-visibility
 * warning for a restored layer that is not public. */
export interface LayerRestoreResult {
  restored: string;
  warnings?: string[];
}

export function restoreLayer(id: string): Promise<LayerRestoreResult> {
  return request<LayerRestoreResult>(`${paths.layers}/restore${query({ id })}`, { ...write, method: 'POST' });
}

/** listDeletedLayers returns the layers still inside the recovery window. An
 * unregistered layer is soft-deleted rather than erased, so the panel has a
 * surface for what is still recoverable. */
export async function listDeletedLayers(): Promise<LayerRecord[]> {
  const body = await request<{ layers?: LayerRecord[] | null }>(paths.layers + query({ deleted: 'true' }));
  return body.layers ?? [];
}

/** BreakGlass is the §4.7.2 override a reingest carries to run inside a
 * freeze window. The registry refuses it without a justification, and the
 * freeze rule requires two distinct approvers, so the surface that offers the
 * override collects both before it sends one. */
export interface BreakGlass {
  justification: string;
  approvers: string[];
}

/** MarkReset is the §4.7.11 mark reset a reingest carries. The registry
 * applies it in the store write that claims the layer for the reingest, so it
 * travels on the reingest request rather than on a request of its own.
 * `toCommit` is the commit the reset records, and an empty value records none.
 *
 * Spec: §4.7.11 (Mark reset), §7.3.1 */
export interface MarkReset {
  toCommit: string;
}

/** reingestLayer runs the ingest pipeline for one layer. The request carries
 * a body only where the caller is overriding a freeze window or resetting the
 * attestation mark, because the endpoint reads break_glass, justification,
 * approvers, reset_attestation_mark, and to_commit there and reads nothing
 * from the body otherwise. An empty commit is left out, because the registry
 * refuses a to_commit it cannot read as a commit name. */
export function reingestLayer(id: string, breakGlass?: BreakGlass, reset?: MarkReset): Promise<IngestSummary> {
  const path = `${paths.layers}/reingest${query({ id })}`;
  if (breakGlass === undefined && reset === undefined) {
    return request<IngestSummary>(path, { ...write, method: 'POST' });
  }
  const body: Record<string, unknown> = {};
  if (breakGlass !== undefined) {
    body.break_glass = true;
    body.justification = breakGlass.justification;
    body.approvers = breakGlass.approvers;
  }
  if (reset !== undefined) {
    body.reset_attestation_mark = true;
    if (reset.toCommit !== '') {
      body.to_commit = reset.toCommit;
    }
  }
  return request<IngestSummary>(path, {
    ...write,
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(body),
  });
}

export function unregisterLayer(id: string): Promise<unknown> {
  return request<unknown>(paths.layers + query({ id }), { ...write, method: 'DELETE' });
}

/** QuotaEnvelope is the §4.7.8 quota read. The limits carry the §7.2.1
 * control-plane names, which are the names the §7.3.3 tenant object reports
 * for the same five numbers. The search QPS, materialization rate, and audit
 * volume limits are the values the registry enforces against the caller's
 * tenant, so they can differ from the stored tenant values. The account menu
 * reads one of the limits, the per-identity cap on user-defined layers. */
export interface QuotaEnvelope {
  tenant_id?: string;
  limits?: {
    max_user_layers?: number;
    storage_bytes?: number;
    search_qps?: number;
    materialize_rate?: number;
    audit_volume_per_day?: number;
  };
}

/** readQuota takes the §4.7.8 quota read. It is an ordinary read an SDK makes
 * against the same endpoint, and the registry gates it on no role. */
export function readQuota(): Promise<QuotaEnvelope> {
  return request<QuotaEnvelope>(paths.quota);
}

/** signOut issues the sign-out route as a POST, which is the method the route
 * answers. The path is the one the posture read reports, so no authentication
 * route path is spelled in this bundle. */
export function signOut(path: string): Promise<unknown> {
  return request<unknown>(path, { ...write, method: 'POST' });
}
