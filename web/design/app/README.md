# Handoff: Podium registry web UI

## Overview

The web UI for a Podium registry — the read surface for people who do not use the CLI or SDK, plus the layer-management surface for administrators and layer owners. Core surfaces (domain browser, search, artifact viewer, similarity analysis, usage, and layer panel), a ⌘K palette, the write flows around layer registration and reingest, and the attestation and trust surfaces: the Attestations tab, the row outcome marks, the layer trust policy and its last check, the Trust page, and Trust coverage. The serving layers of same-ID copies are in §17, and the version picker in §18.

The authority for what the UI does is `spec/13-deployment.md` §13.10 and the design brief derived from it. Where this handoff and the spec disagree, the spec wins.

## About the design files

The two HTML files in this bundle are **design references**, not production code. They are static prototypes showing intended look, structure, and states. Recreate them in the target codebase's environment using its established patterns.

The brief states the SPA is being rewritten in **React**, served from `web/` and embedded into the binary by `web/web.go`. Assume no server-side rendering: first paint, loading, and empty states are the client's problem.

Do not copy the inline styles out of these files. They are inline because of how the prototypes were authored, not because that is the recommended approach.

| File | What it holds |
|:--|:--|
| `Podium App.dc.html` | 101 screen mockups, grouped in numbered turns. Open it and read the board ids (14a, 17c, 22a…) — this README refers to them. |
| `Podium UI Inventory.dc.html` | 88 components with every state in both themes, the color tokens, the type scale, and a complete "what uses what" dependency table. Build from this file. |
| `support.js` | Runtime for the two HTML files. Not part of the design. |

Open either file directly in a browser. No build step, no server.

## Fidelity

**High fidelity.** Colors, type, spacing, and copy are final. Recreate them faithfully. Where the mockups and this README disagree on a number, the mockups are correct.

Two caveats: the boards are drawn at a fixed 1440px width and have no responsive behaviour, apart from the 390pt phone boards 23i, 23j, 25e, and 25f, and nothing in them is interactive. Most hover and focus states are documented below rather than demonstrated; the tooltip boards (24a–24d) and the inventory draw the hover and focus states of the attestation marks and controls.

---

## Design tokens

Two sets, one name per role. **Components must never hard-code a hex.** The dark theme is the same component with a different token set — no `isDark` branches in component code.

| Token | Light | Dark | Role |
|:--|:--|:--|:--|
| `page` | `#f4f1ea` | `#0c0f16` | app background behind the shell |
| `surf` | `#ffffff` | `#171b28` | cards, rails, raised surfaces |
| `surf2` | `#fcfbf6` | `#141824` | inset areas, table headers, footers |
| `ink` | `#14130f` | `#eaeef7` | primary text |
| `sec` | `#43413a` | `#c4cbdb` | body text |
| `meta` | `#63604f` | `#9aa3ba` | secondary text |
| `faint` | `#6f6c5e` | `#7a8399` | tertiary text, labels |
| `bd` | `#d9d5c6` | `#2b3145` | borders |
| `b2` | `#e4e0d2` | `#232838` | dividers, inner rules |
| `chip` | `#eae7d9` | `#212739` | filled chips, inactive segments |
| `acc` | `#ffa424` | `#ffa424` | accent — identical in both themes |
| `accD` | `#f2861a` | `#ffa424` | accent, logo mark only |
| `onAcc` | `#14130f` | `#14130f` | text on accent |
| `link` | `#a8480a` | `#ffa424` | links, artifact ids |
| `wash` | `#fff3e2` | `rgba(255,164,36,.1)` | accent background |
| `cbd` | `#f5cd9b` | `#4a3a22` | accent border |
| `danger` | `#b3341c` | `#ff6b4a` | destructive, rejections |
| `dangerBg` | `#fdeee9` | `rgba(255,107,74,.12)` | destructive background |
| `dangerBd` | `#f0c4b8` | `#5c2a1e` | destructive border |
| `ok` | `#3f8f66` | `#5fbf8f` | success, the require dot, the verified shield |
| `okInk` | `#2f7a55` | `#5fbf8f` | success text: the verified badge and verdict, "Copied", "Valid.", the switch when on |
| `okBg` | `#e7f3ea` | `rgba(95,191,143,.12)` | verified badge background |
| `okBd` | `#b9dcc6` | `#2f5a45` | verified badge border |
| `controlBd` | `#63604f` | `#7a8399` | unchecked checkbox and radio border, 1.5px, which reaches 3:1 against the ground in both themes |
| `scrim` | `rgba(20,19,15,.42)` | `rgba(6,8,13,.62)` | behind dialogs |

Shadows: card `0 1px 2px rgba(20,19,15,.06)` light / `0 1px 2px rgba(0,0,0,.4)` dark. Dialog `0 30px 60px -24px rgba(20,19,15,.45)` light / `0 30px 60px -24px rgba(0,0,0,.8)` dark.

Radii: 5px badges · 6–8px inputs and buttons · 9–11px cards and panels · 14px dialogs · 100px pills.

### Type

**Space Grotesk** 400/500/600/700 for prose and UI. **JetBrains Mono** 400/500/700 for anything an implementer or the API would treat as an identifier — artifact IDs, domain paths, versions, hashes, error codes, counts, timestamps, keyboard hints, section labels. **Anton** only in the wordmark.

| Role | Size / weight / spacing |
|:--|:--|
| Page title | 29–30px / 700 / `-.025em` |
| Section title | 21px / 700 / `-.02em` |
| Subsection | 19–20px / 600 / `-.02em` |
| Body | 15px / 400 / 1.6 |
| UI default | 13.5px / 400–500 |
| Dense UI | 12.5px / 400 |
| Mono body | 12.5–13px |
| Mono meta | 10.5–11.5px |
| Section label | 10–11px / 600 mono / `.07–.12em` / uppercase |

Spacing runs on a 4px grid; the common steps are 6, 8, 10, 12, 14, 16, 18, 22, 26, 30, 40.

---

## Layout shell

Every screen except the sign-in dialog is the same shell.

- **TopBar** — 52px tall, `surf`, 1px `bd` bottom border, 16px horizontal padding, 16px gap. Left to right: wordmark (24px mark + Anton 17–18px uppercase, `.03em`); registry hostname in 11px mono `faint` behind a 12px left padding and a 1px `b2` rule; flexible spacer; search trigger; 1px × 22px divider; Docs link (12.5px, `link`, external arrow, `white-space:nowrap`); divider; identity cluster.
  - The **search trigger** is 32px tall, `flex: 1 1 300px; max-width: 300px; min-width: 150px`, 1px `bd`, 8px radius, `surf2`, holding a magnifier, "Search artifacts", and a ⌘K key hint. It is a button that opens the palette, not an input.
  - **Identity** is a 24px circular `chip` avatar with mono initials, the email at 12.5px, and an `ADMIN` badge when applicable. Anonymous replaces the cluster with a primary "Sign in".
- **Sidebar** — 268px fixed, `surf`, 1px `bd` right border, full height, flex column. Nav items (Browse / Search / Similarity / Usage / Layers / Trust) at 13.5px in 7px-radius rows, active row filled `chip` at weight 600. Similarity carries a right-aligned mono count of entries in `faint`. Then a `CATALOG` section label with the depth marker ("3 levels") right-aligned. Then the tree. A footer pinned to the bottom by `margin-top:auto` states "4 layers · 312 artifacts" and "ingested 6m ago" in 10.5px mono.
  - **Trust** is an admin entry. It is drawn only where the posture read reports `manage_any_layer` true, which is the arm on which the trust floor read admits a caller; a reader the read would refuse, and a reader whose posture read did not answer, see no entry.
  - Anonymous drops the **Layers** nav item (Similarity and Usage stay — every number covers only what the caller can see) and adds "Not signed in" to the footer under the counts, which cover only what the caller can see. It keeps the depth marker.
- **Main** — `display: grid; grid-template-columns: 268px 1fr`. Content padding is `26px 30px 40px`, max width 1120–1180px.
- A **PageBanner**, when present, sits between the TopBar and the grid, full width.

---

## Screens

Board ids refer to `Podium App.dc.html`.

### 1. Domain browser — 14a (light), 15a (at scale), 20a (table states), 14f (anonymous)

**Purpose:** the entry point and primary navigation. Backed by `load_domain` for the header and the subdomains, and by the domain listing, `GET /v1/domain_artifacts`, for the one table of the domain's artifacts.

Breadcrumb, then an h1 with count badges beside it, then the description at 15px/1.6 with `text-wrap: pretty` capped at 720px, then keyword pills. The artifact badge states the listing's two counts, "3 HERE · 22 IN ALL", or one figure where they are equal; the second badge counts the subdomains. Subdomains follow as compact tiles in a 6-column grid on every domain page, in the order the `load_domain` response lists them. The `SUBDOMAINS` label carries the count right after it, 10px away, and the filter field and the grid/list toggle close the row at its right edge; a "Show all 24 subdomains" control follows the grid. A tile names its subdomain and carries no count. Below 900px the grid fits tiles of at least 140px, two across at 375px, and a name breaks at its hyphens. The table follows. The page lists artifacts nowhere else: the `load_domain` notable list and its rendering note are not drawn.

Behaviour the API forces:

- **One table, two sets (14a, 15a).** The table reads the listing 25 rows at a time. A segmented control in the section row chooses "This domain" (the direct set, `include_subdomains=false`) or "Including subdomains" (the subtree set), each segment with its count from `direct_count` or `subtree_count`. The address carries the choice (`#/domain/finance%2Fap?subdomains`), and an address without it reads "This domain". Where the two counts are equal, which holds on every domain without subdomains, the control is not drawn and the table lists the direct set, reading the listing again as the direct set where the address names "Including subdomains" (20a).
- **Columns.** Artifact, Type, Version, Loads, and Description, with a Domain column after Artifact under "Including subdomains". The Domain cell states the row's `domain` relative to the page and is blank for the page's own domain. The Artifact cell holds the identifier relative to the row's domain, the outcome mark, `from <layer>`, `★ CURATED` where the row's `featured` is true, and `↑ FROM <subpath>` where the row carries `folded_from`. The Artifact column is at least 34ch wide, which holds a name at its 32-character cap on one line with `from <layer>` beside it or on the line below, moving as one unit; a longer name breaks at its hyphens. Description takes the remaining width, and descriptions are one clipped line.
- **Order, filter, and pages.** Every header orders the table by the listing's sort key for that column (Artifact is `id`), and a second press reverses it; Loads opens descending. The filter sends its text as `query`, which matches the ID, the name, and the tags. A change of the choice, the order, or the filter reads from the first page. Under the table, "Showing 25 of 186" counts against `matched`. The table grows as the reader scrolls: when a sentinel under the last row comes within one screen of the viewport (an IntersectionObserver with a one-viewport root margin), the table reads the next page with the response's cursor and adds its rows. There is no next-page button. One page is read at a time, and "Loading more artifacts…" in 11.5px mono `meta` stands beside the count while it is in flight. A short first page keeps reading until the sentinel leaves the margin or the list ends. A polite live region announces "Showing 50 of 186 artifacts." when a page adds rows.
- **Usage.** The Loads column shows each row's loads for the last 30 days, filled in lazily from one batched `POST /v1/usage` for the rows on screen, without `copy_layer` (§10). A usage read that fails leaves the figures out without an error.
- **States (20a).** A filter that matches nothing and a domain with nothing the reader can see keep the column labels and state the absence under them. A refused or failed listing read is a sentence in place of the table, followed by its §6.10 code where the response carried an envelope, and the tiles stay. A next page that fails is stated under the rows, which stay, with "Try again", and the table does not retry it on its own. A "Try again" pressed from the keyboard or activated by an assistive tool moves focus to the link of the first row the page added, or back to the control when the page fails again; only a press that began with a pointer on the control leaves focus where the pointer put it.
- **Rows link** to the artifact's address with no layer and no version.
- **Anonymous (14f).** A neutral PageBanner reading "You are not signed in. Sign in for a personalized view of the catalog." It carries no control; the Sign in control is the top bar's. The layer panel is hidden from the nav. Nothing states or implies that hidden artifacts exist.

### 2. Search — 14b, 20b

Backed by `search_artifacts`. Filters are fixed by the spec to **type, scope, and tags**.

A 46px search field with a blinking accent caret, then a filter row: active filters as filled accent pills with a remove affordance, inactive as outlined, plus a dashed "+ tag". The result count sits at the row's right as "Showing 6 of 143".

- The match count is taken **before** truncation, so N-of-M is normal, not an error. Offer the §5 recovery path: narrow with filters, drill into a subdomain, or run a more specific query.
- **Relevance** renders as four bars, not a number. A vector-only match returns score 0 — render **no bars at all** and put a "matched by meaning" tag in the metadata row. The bar column keeps its width so rows stay aligned.
- **Sensitivity** is an outlined badge in the metadata row, the same weight as type and version. It is informational, never an alert, and is absent on unclassified artifacts.
- **Outcome marks and Verified only** — see §12.
- **Usage** — a `30 DAYS` line under the tags, above a dashed rule: on-demand loads · preloads · search hits, from one batched `POST /v1/usage` for the visible page. Placeholders while it loads; left out if it fails (§10).

### 3. Artifact viewer — 14c, 15b, 15c, 20c, 20d, 20e, 20f, 21d

Backed by `load_artifact`. Two columns: content at `1fr`, a 316px rail on `surf2` with a 1px `bd` divider.

Header is breadcrumb, h1, type and version badges, description. Then tabs: **Rendered · Frontmatter · Authored source · Resources · Similarity · Attestations**. The Attestations tab is present under every outcome; see §11. Resources carries a count; Similarity carries a warning count (`wash` fill, `cbd` border, `link` text) — see §9.

- **Rendered** — markdown as a document. Headings 20px/600, body 15px/1.65, ordered lists 1.75 line-height, inline code in `chip` at 13.5px mono with 4px radius.
- **Frontmatter (15b)** — a full-width property table with a Table / Raw YAML toggle. The block is raw YAML parsed **client-side**, so a parse failure is a real state: the tab badge becomes `!`, an error banner says "Invalid syntax" with the parser's line and column, and the raw block renders below with the offending line highlighted in `dangerBg`. Nothing else on the artifact is affected.
- **Authored source (15c)** — the file byte for byte, line numbers in a `surf2` gutter, Copy and Download. Populated only for skill artifacts and cleared when the manifest arrives by link; the tab must be able to disappear without leaving a hole.
- **Resources (20f)** — a table of file, format, size, delivery, and a Download action on every row. Inline and fetched files are **one list** distinguished by a `delivery` column, not two lists. No previews: every file downloads, and a "Download all ↓ 168 MB" control sits above the table. The selected row is tinted `wash` with an inset accent bar and drives a SELECTED detail card below it.
- **Body fetched from object storage (20d/20e)** — a large manifest arrives as a presigned URL. While fetching, the body area shows a spinner and "Fetching the artifact."; the rail is already populated because metadata came with the registry response. On failure, the danger banner "The registry did not answer this request." with the error and Try again sits **in the body area only** — the rest of the page stays usable.
- **Copies in several layers** — the served-from line, the copy banner, and "No such copy" are in §17.
- **Rail** — PROVENANCE (layer, visibility, ingest ref, content hash), FRONTMATTER as a property table, RELATIONS (the artifacts that depend on this one, grouped by relation as "delegated to by" and "referenced by", fetched on a second request via `handleDependents`), RESOURCES split into inline and fetched-on-demand. Each section needs an absent state; use the inline EmptyState ("Nothing depends on this artifact.").
- **Authorship in the rail** — a short AUTHORSHIP section directly after PROVENANCE on every tab; see §11.
- **Usage in the rail** — a USAGE section after AUTHORSHIP on every tab: 30 daily on-demand load bars (today in accent), on-demand loads, preloads, search hits, last loaded on demand, last preloaded, and an "Open in Usage" link that opens the Usage page on the copy the section counts (`#/usage/<id>@layer:<layer-ref>`), where the By artifact table lists that copy's entry, a line reads "Counting the copy in team-finance.", and **Count every layer** returns the table to the ID across every layer. It loads on its own request after the page. No activity reads "No on-demand loads, preloads, or search hits in the last 30 days." — also what a hidden or unknown artifact returns. If the request fails the section is not rendered.
- **Similarity in the rail** — a SIMILARITY section after USAGE on every tab: how many artifacts overlap and the strongest similarity, how many share wording, whether the description is long enough, and a link to Similarity analysis. Absent state: "No overlapping artifacts". On an older version the section opens with a note that names the version its figures describe (§18).
- **Versions.** `load_artifact` defaults to latest but takes any version. The version badge in the header opens a combobox over the copy's versions (§18), and viewing an older version puts an accent notice across the page with a "Go to v2.3.0" link.

### 4. Layer panel — 14d, 14e, 17f, 17g

The only surface with writes, and the only one whose contents differ by role.

Header with title, description, and actions: "↺ Recently unregistered · 3" and "Trust coverage" as quiet accent links, then "Register layer" (primary) and "Reingest all" (secondary). Below, a label reading "PRECEDENCE — DRAG OR PRESS THE ARROW KEYS ON A HANDLE TO REORDER / lower row wins" — **the winning end must be labelled**, not implied by position — and under it "Every user-defined layer composes above every admin-defined layer, so a row moves within its own block." On a read-only registry the label reads "PRECEDENCE — REORDERING IS UNAVAILABLE WHILE THE REGISTRY IS READ-ONLY" (14e).

The table columns are drag handle (34px), layer, source, visibility, trust, last ingest, actions (120px). The Trust column and the trust detail are in §13. All rows share one grid.

- **Visibility is a union of grants**, not one value. A layer can be organization-wide *and* group-scoped; render every grant as a chip in one wrapping cell. A layer with none shows a hollow "no grants" chip.
- **Source types are pluggable.** An unknown type still renders: a generic chip with the type name, its details behind a Disclosure ("▸ 4 source fields"), actions unchanged.
- **Roles.** An administrator manages every layer. An ordinary user sees all of them but acts only on their own; the rest show "Admin-owned" in place of actions. The layer list endpoint is not scoped by caller, so this split is presentation over a list the server hands you whole.
- **Read-only mode (14e).** `§13.2.1` puts a marker on read responses, so present the state **before** a write is attempted: one banner reading "Something went wrong — the registry is temporarily read-only. Browsing and search still work.", every write control muted at once. Never a failure per button press.
- **Layer whose ID breaks the rule (14d).** A registry of an earlier release admitted any layer ID, and the layer list marks such a layer with `invalid_id`. Its row carries a danger badge "invalid ID" beside the name and, under the order line, "This ID breaks the layer ID rule, so the registry serves nothing from this layer. Unregister it, then register its source again under an ID of lowercase letters, digits, "-", "_", and "."." The registry takes no update, reorder, reingest, or restore of it, so the row offers Unregister as its one action, cannot be dragged, and Reingest all skips it. The list carries such a layer to an administrator and to the owner of a user-defined layer alone. On Recently unregistered (17g) such a layer has no Restore, and its row reads "Its ID breaks the layer ID rule, so it cannot be restored."
- **Recently unregistered (17g).** Unregister is a soft delete recoverable for 30 days. The lead reads "A layer stays restorable for 30 days, after which it is erased." The table lists layer, source, artifacts, unregistered date, erase date with a depleting bar, and Restore. No layer read carries an artifact count, so every Artifacts cell reads "unreported". A sentence under the table states "Restoring puts the layer back at its previous precedence. Its copies are served again beside the copies other layers stored meanwhile, by the same precedence." Accent marks three days or fewer.

### 5. Layer write flows — 17a, 17b, 17c, 16a, 16b, 15f

**Register (17a/17b).** A Modal at 680px whose body scrolls between a fixed header and a fixed footer; 17a and 16b are drawn with the body scrolled to the visibility set. The description reads "A layer points at a source Podium ingests. Its place in the order decides who wins when two layers carry the same artifact ID." The body runs: Layer ID beside Layer class ("A layer for the whole tenant" or "Your own layer", drawn where the caller may register both); the Git repository / Local folder segmented control beside Repository or Local path; Ref beside Root, then Username beside Token, for a git source; a field note under the source; visibility as four combinable **checkboxes** — Public, Organization, Groups, Specific users — in a two-column grid under the lead "Grants combine, and anyone matching any of them sees the layer."; and the Trust section (25g–25j). A checked axis that carries a member field takes the whole row. A required field's label carries `REQUIRED` in `danger`. The Layer ID field holds the write until the trimmed value meets the layer ID rule, and the footer then reads "A layer ID is 1 to 64 characters: lowercase letters, digits, "-", "_", and ".", beginning and ending with a letter or a digit. "overlay" is reserved."

- The **group picker (16a)** sits under the Groups field, **in flow** rather than as an overlay, so the dialog does not have to grow around it. It lists the groups other layers already grant, narrowed by the name being typed and without the names the field already holds: a `GROUPS ALREADY GRANTED` head with "2 of 2 match", the rows with the highlighted one filled `chip`, and "Type to narrow. ↑↓ to move, ⏎ to select." Where nothing matches it reads "No group granted elsewhere matches “sec”." The members the field parses stand under it as tokens, and each token removes itself (16b).
- One line, marked ◉, states the consequence in the reviewer's terms over the whole selection: "Everyone in this tenant will see this layer — the organization grant already covers platform-eng and secops.", "Only platform-eng and secops will see this layer.", or, with no grant (17b), "No grants — the registry stamps this deployment's default visibility, which is public on a standalone with no identity provider. The registered row states what it applied."
- A note between the body and the footer reads "Visibility can be widened and withdrawn later from Edit." for a layer for the whole tenant, and "Visibility is fixed at registration." for a layer of your own, which draws no visibility set and carries the field note "A layer of your own is visible to you alone, and it counts against the layer limit an administrator sets." (17c).
- The footer states "Registers at the end of the order, where the last row wins." beside Cancel and **Register**. While a required field is missing, the line names it in `danger` ("Name the layer ID before registering.") and Register is disabled.
- **Layer cap (17c).** The registry refuses past the per-user limit with an error carrying the limit and current count. Render it at the top of the form the user is filling in, as a danger banner: "You have reached your layer limit — 3 of 3.", the code `quota.layer_count_exceeded`, and "Unregister a layer you no longer read from, or ask an administrator to raise the limit." — not as a generic failure.

**Secret reveal (15f).** Registering a git layer returns a webhook URL and an HMAC secret. The URL is permanent; the secret is returned only here and on rotation. The dialog opens with an accent banner, "Layer acme-design-artifacts is registered." Put the secret in a dashed accent block with a `SHOWN ONCE` badge, a Copy action, and the line "The registry stores a hash of the secret rather than the secret. Once this dialog closes it cannot be shown again, and a replacement takes a rotation." Done stays disabled until "I have stored the secret." is ticked, and the dialog does not dismiss until then. A note states "Registering does not ingest. The layer serves no artifacts until its first ingest, which the Reingest control on its row runs." A local-path layer returns neither value, so the dialog then holds the banner, the note, and Done.

**Unregister (17f).** A confirmation stating **both halves**: "Its artifacts disappear from every caller’s view." with "They leave the catalog the next time each caller syncs." and "How many is unreported: no layer read carries an artifact count." *and* "Recoverable for 30 days." with the erase date. Requires the layer ID typed to confirm; while the typed text does not match, the footer reads "Type the layer ID to confirm the unregistration." in `danger` and "Unregister layer" stays disabled.

**Update.** The Trust section of the update dialog is mocked in 25g and §14; the rest of the form is not. `POST /v1/layers/update` patches visibility, ref, root, local_path, owner, force_push_policy, and rotates the webhook secret. On a user-defined layer the registry ignores owner and visibility and still answers 200 — so the form must not offer controls for values it cannot change. Rotation reuses the 15f reveal and needs a disabled state on a local layer.

### 6. Reingest — 17d, 17e, 18a, 18b, 18c, 18d, 18e

`POST /v1/layers/reingest?id=` runs the whole pipeline **inside the request**. No job id, no progress channel.

- **One layer (17e)** — a single spinner, an elapsed clock, and a plain statement that nothing is reported until the request returns. "Stop waiting" abandons the wait, not the ingest.
- **All layers (17d)** — one request per layer in sequence. A row changes only when its own request returns; do not fabricate progress. Finished rows show what their response actually returned ("61 accepted · 0 rejected").
- **Summary (18a)** — five stat cards from the response: `accepted`, `idempotent` (as "unchanged"), `rejected`, `conflicts`, `lint_failures`. **Only counts the API itemises are clickable** — `artifacts`, `rejected`, `conflicts`, `embedding_failures` and `advisories` come back as lists; `lint_failures` is a bare `len()`, so it is captioned "count only" and links to the ingest log. Non-blocking advisories follow with severity, artifact id, code, and message, capped with a "See all 14".
- **Detail (18b)** — tabs for Accepted, Rejected, Conflicts, Advisories. A rejection carries `artifact_id`, `code`, `reason`. A **conflict is an immutability violation**: same version, different content, carrying `old_hash` and `new_hash`, and the fix is bumping the version. A layer that carries an artifact ID another layer also carries stores its own copy (§17), so a shared ID is no rejection reason.
- **Whole snapshot rejected (18c)** — when nothing was accepted and nothing was idempotent, the endpoint returns **HTTP 409** `ingest.immutable_violation` with the conflicts in the error details. That is a different screen: "Nothing was ingested", the layer unchanged, not retryable until the content changes.
- **Break-glass (18d)** — reingesting during a freeze window requires `break_glass`, a non-empty `justification`, and **two distinct approvers**. A destructive-tone confirm; the action is recorded in the audit log.
- **Queued (18e)** — with no ingest runner wired the handler answers `queued` with no summary. There is nothing to wait for; say so and point at the layer's last-ingest time.

Error codes to branch on, from `writeReingestError`: `ingest.frozen`, `ingest.history_rewritten`, `ingest.lint_failed`, `quota.storage_exceeded`, `quota.audit_volume_exceeded`, `ingest.public_mode_rejects_sensitive`, `ingest.source_unreachable`, `registry.unavailable`.

### 7. Command palette — 19a, 19b, 19c

⌘K from anywhere. A 660px panel over a scrim, 96px from the top.

**Artifacts only** — domain navigation lives in the tree. Typing shows a group heading with the count, rows of artifact name, path, type and version, and a keyboard footer: ↑↓ navigate, ⏎ open, ⌘⏎ for all results on the Search surface, esc. Just-opened shows recent queries plus the inline filter syntax (`type:skill`, `tag:review`, `scope:platform`), which teaches the query language the Search page exposes as chips. No match offers a spelling correction and says nothing about what might be hidden.

### 8. Authentication — 15i, 15j, 15k, 15l

Sign in is a 470px dialog: the mark, "Continue with Acme SSO", and a device-code alternative. The device-code step is titled "Approve this sign-in" and gives an "Open sso.acme.com/device ↗" button beside a copyable code, with a spinner and an expiry countdown.

Session expiry is one sentence — "Your session has expired. Please log in again." — over the page the user was on, which is **kept, not cleared**. It is a danger banner at the top of the content, followed by "Sign in" where the deployment runs the browser sign-in, and by a retry and a sentence where it does not (15k). The account menu carries the signed-in identifier, the Appearance switch (System / Light / Dark), the layer quota where the quota read reports one ("3 user-defined layers"), and Sign out (15l). It does **not** list group memberships; a user can be in many.

### 9. Similarity — 21c, 21d, 21e

Backed by `GET /v1/overlap?threshold={0.5–1.0}&artifact={id}`. Same authentication as `search_artifacts`; any caller who can search can read it, and it covers only artifacts that caller can see. Every diagnostic carries the artifact's `description`, `type`, and `layer` (the layer serving the current version); every peer carries the same three plus `similarity`, and `computed_at` for semantic peers. Codes: `lint.semantic_overlap` (similarity), `lint.colliding_descriptions` (word overlap), `lint.thin_description`. The admin-only rebuild endpoint has no UI.

- **Similarity analysis (21c).** Top-level page from the Similarity nav item. Clusters only: one entry per artifact with overlaps, with that artifact's similarity and word-overlap diagnostics **combined into one entry**. Thin descriptions are not listed here. No filters, no model or on/off state shown. Header: title, an `N ARTIFACTS` badge counting the listed artifacts, and the threshold RangeSlider; one line of description. Below, a 500px-tall two-pane panel:
  - **ClusterList** (340px, `surf2`) — sticky `N ARTIFACTS · STRONGEST` header; rows of artifact id, layer, and strongest scores (`0.91 · 80%`); the selected row tinted `wash` with an inset accent bar. **Scrolls on its own.**
  - **Detail** — scrolls independently: artifact id (17px mono, `link`), type badge, layer, description at 15px, the MessageBox, then the OverlapTable.
- **Similarity tab (21d).** Read with `?artifact=`. Intro line and RangeSlider, the MessageBox, then the OverlapTable (`OVERLAPS WITH · LAYER · SIMILARITY · WORD OVERLAP`). Rows are buttons: selecting one shows DescriptionCompare below — heading `trace-review vs. span-audit`, the similarity and when it was computed, an "Open …" link, and the two descriptions side by side. **There is no Compare button.** A status line for description length follows.
- **Scores.** Similarity is the cosine of the embeddings: orange bar plus decimal (`0.912`). Word overlap is shared words: grey bar plus percent (`72%`). The scales are not comparable — never one column, never one sort. A missing score is an em dash.
- **Messages.** The API's `message`, verbatim, one line per diagnostic, all in one box (`wash`, `cbd` border). The dot is orange for similarity, grey for word overlap. A line too long for the box ends in an ellipsis and shows in full on hover.
- **Threshold.** Applied at read time, filters `lint.semantic_overlap` only, so word-overlap entries show at any setting. The slider shows the value as an `≥ 0.85` tag; default comes from the server.
- **States (21e).** No clusters at the threshold; nothing overlaps on the tab (a hidden or unknown id returns an empty 200 and **must render identically**); a thin description only. When `semantic_overlap.state` is `off`, hide the slider and the Similarity column without comment.

### 10. Usage — 22a, 22b, 22c

Backed by `GET /v1/usage` and `POST /v1/usage` (same parameters; the UI uses POST for artifact lists). Window: `days=N`, or `from`/`to` (default the last 30 days); `layers` (max 100), `artifacts` (max 500); `granularity` none|day|week|month, which adds a `series` that always sums to the totals. Three levels come back — `totals`, `layers`, `artifacts` — each with `loads`, `syncs`, `search_hits` and breakdowns `by_client` and `by_harness`; artifacts also carry `type`, `layer`, `last_loaded`, `last_synced`. Every number covers only layers the caller can see, and a hidden or unknown layer or artifact answers like one with no activity. Both methods are reads, so a read-only registry still serves them. Bad parameters return 400 `registry.invalid_argument`.

What counts: a **load** is a successful `load_artifact` (each item of a batch) from an agent, SDK, or CLI; a **sync** is the same call from `podium sync`; a **search hit** is one per artifact in the first 10 results of a search with a query. Counts are per UTC day.

Names in the UI: the API's loads and syncs are shown as **on-demand loads** and **preloads**, because a preload is written into a workspace ahead of time and the harness then reads the local copy, which the registry never sees. Search hits keep their name. Each label carries a tooltip with its definition: on-demand loads are "Fetched from the registry when an agent, an SDK program, a CLI command, or the web UI needed it.", preloads are "Copied into a workspace ahead of time by podium sync. Each sync run counts once per artifact, and later use of the local copy is not counted.", and search hits are "Appeared in the first 10 results of a search with a query." A title that sums both reads *All loads*.

- **Usage page (22a).** Top-level page from the Usage nav item. Header: title and a 7d / 30d / 90d / Custom… Segmented, which is the only statement of the window in the header. Custom… opens From and To date fields filled with the range on display, so To starts at today and From at the start of the preset window. Then:
  - Two **StatTiles**: *On-demand loads* and *Preloads*, each with its label, an ⓘ beside it that shows the definition on hover, on keyboard focus, and while a press holds it open (a second press, Escape, or leaving it closes it), its total and a daily sparkline (request `granularity=day`). Search hits has no tile.
  - One card with two **BreakdownBars**: *All loads by client* (mcp, cli, sdk, a caller's own name, other, unknown) and *All loads by harness*, each part named as the report names it, with `other` and then `unknown` last.
  - **By layer** — a Disclosure, **collapsed by default**, summarising the layer count and the leader. Expanded (22b): a table of layer, **ShareBar** ("Share of all loads": the layer's part of the loads and preloads summed over every layer, drawn as a bar with the percentage beside it, the largest in accent), on-demand loads, preloads, search hits.
  - **By artifact** — expanded by default. Filter by artifact id, Type and Layer menus, a ResultCount, and a DataTable sortable on On-demand loads (default, descending), Preloads, Search hits, and Last loaded. The On-demand loads, Preloads, and Search hits cells each carry a small bar relative to the largest value of that column among the rows shown. The table loads its next page when the reader scrolls to its end. Artifact ids link to the artifact page.
- **Elsewhere.** Search results (14b, 20b) and the artifact rail (14c, 15b, 15c, 20c–20f, 21d) show per-artifact usage for the last 30 days, and the domain table (14a, 15a) its loads — see §1–§3. Lists send `POST /v1/usage` with the ids they have not read yet, at most 500 per request, after the rows render. The domain table reads each page of rows as it arrives, so the rows already shown keep their figures and never return to a placeholder; a row whose read is in flight is a placeholder, and none is drawn as 0 before its read answers.
- **States (22c).** Loading shows placeholders in the usage slots only. No activity has its own copy. **A failed usage request is not an error state**: the rail section and the list lines are simply left out — no message, no retry.

### 11. Attestations in the artifact viewer — 23a–23j

Backed by the §7.2 members of `load_artifact`: `attestation_outcome`, `attestations`, and `package_digest`. The browser verifies no bundle and no signature, and the UI draws neither `delivery_hash` nor `delivery_signature` under any outcome. Every mark states the registry's claim, so a verified outcome names the registry as the party that verified.

**Attestations tab (23a–23f).** The last tab, after Similarity. The page address names it (`?tab=attestations`) beside a version pin where the address carries one, and a move to another version keeps the open tab. The content is a column of parts 24px apart at 13.5px.

- **Outcome.** The full OutcomeBadge leads: "✓ Verified by this registry at ingest", "✕ Attestation failed", or "– Not checked". Under a verified or failed outcome a 12px `meta` line follows: "Checked against the trust policy of `acme-finance` 3d ago.", with the layer ID as an isolated mono run and the evaluation time on its title. A failed outcome puts a FailureStatement between the two: the sentence in `danger` at weight 600, then the code linked to the troubleshooting page, the constraint, and "requirement N" counted from zero (23e).
- **Not checked (23g).** The badge and nothing else: no list, no digest, no command. Listing unverified links under "Not checked" would read as a weaker kind of verified.
- **ATTESTATIONS.** One entry per element of `attestations`, in the order the registry serves them, which puts verified links first, separated by hairlines. The head line holds the predicate name at 13.5px/600 ("Build provenance" for the SLSA provenance types, "Podium subjects v1" for Podium's subjects type, the URI otherwise), the verdict in `okInk` or `danger`, and at the right "Signed 3d ago · Download bundle", which stays right-aligned when it wraps. Under it, a label and value list at 12.5px with a 110px label column in `meta` and a 14px gap (on a phone the label stands over its value): the signer where the link is verified, and `type` with the full predicate URI. An unverified link carries no signer (23c). Download bundle reads `GET /v1/attestations/{digest}` with the caller's identity and saves `sha256-….sigstore.json`; a refusal is stated on the line as "Not downloaded: `code`".
- **Signer.** A key signer is a `signing key` row with the whole identifier and a CopyButton (23c). A certificate signer is a disclosure whose summary reads `acme/finance-skills · podium-attest.yml @ main` and which opens to `instance`, `issuer`, and `identity`, the last two with a CopyButton each (23a). See SignerLine in the inventory for the reading rules.
- **PACKAGE.** `digest` with the whole `package_digest` and a CopyButton, when the response carries it.
- **CLIENT-SIDE VERIFICATION.** `podium verify <artifact id>` in a `chip` box, max 560px, 6px radius, wrapping after each `/` of the ID, with a compact CopyButton at its top right and the copy report to the button's left. Under it: "The command checks the latest version, v1.2.0.", because the command takes no version.
- Every signer identity and predicate type is escaped, bounded to 96 characters, and drawn as its own bidirectional run (BoundedValue).

**Authorship in the rail (23a–23h).** A short section after PROVENANCE: the AUTHORSHIP label, the rail OutcomeBadge ("✓ Verified at ingest", "✕ Attestation failed", "– Not checked"), one line, and "Authorship details →", a link with no underline, to the tab. Verified: `signed by` the first verified signer, a key identifier elided as `sha256:f10b…7707` and a certificate line clipped at the rail's edge, then "and N more" for other distinct signers compared by instance, issuer, and identity; then `checked` with the time. A response that lists no verified link names no signer. Failed: the failure's sentence in `meta`. Not checked: the badge alone, with no link.

**Phone (23i, 23j).** The tab strip scrolls on its own and the page never pans sideways; each label stands over its value; the command wraps after each `/`.

### 12. Outcome marks in search and domain rows — 24a–24f

Backed by `attestation_outcome` on each search result and on each row of the domain listing.

- **Marks.** A 16px shield with a tick in `ok` for verified; a shield with a cross in `danger` followed by "Failed" at 12px/600 for failed. A row that was not checked draws nothing (24a). The two outcomes differ in shape and text as well as colour. Search results carry the mark after the version. The domain table (24e, 27c) carries it in the Artifact cell beside the identifier, 8px after the link, because it has no column for it, on both sets. A focused mark takes a 2px `link` outline, offset 2px.
- **Tooltip (24a–24d).** Each mark is a button in the focus order whose accessible name is the outcome and whose accessible description is the tooltip. The tooltip opens on hover, on keyboard focus, and on a tap; a keyboard press on the mark only opens it, and Escape is the keyboard's close. It closes on Escape, on a second tap, when another mark's tooltip opens, when its mark scrolls out of view under the top bar or past the bottom of the viewport, and when the pointer is over neither the mark nor the tooltip and the mark does not hold focus. An open tooltip never covers the top bar, and one tooltip is open at a time. A tooltip closed because another opened or because its mark left the view opens again on the next hover or focus of its mark; one the reader dismissed stays closed until pointer and focus have both left the mark. Verified reads "**Verified at ingest** The registry checked this version against its layer’s trust policy when it ingested it." Failed reads "**Attestation failed**", the failure's sentence, and the code in mono. Ink ground, page-colour text, 12.5px, 6px radius, at most 300px, positioned against the viewport above the mark or below it where there is no room.
- **Verified only (24c, 24d).** A switch beside the search field, 30 × 18px, `meta` off and `okInk` on. It sends the attestation outcome filter with `verified`, so the registry filters before ranking and "Showing 3 of 3 matches" counts verified artifacts alone. The page address carries it (`#/search/invoice?verified`). An empty result names it: "Widen the query or turn off Verified only."

### 13. Layer panel trust — 25a–25f

Backed by the trust members of the §7.3.1 layer object and the reingest response. The panel verifies nothing.

- **Trust column (25a).** The header names the fact, so the cell holds the TrustModeMark alone: `none`, `warn`, or `require` in 12.5px mono with a 7px dot in `bd`, `acc`, or `ok`. An empty mode reads `default`, with the resolution rule on its title, because the mode it resolves to depends on the tenant trust floor and the registry default, which the layer object does not carry. A recorded status other than `ok` adds "Last check failed" in `danger` with the code on its title. The cell is the disclosure for the row's trust detail.
- **Trust detail (25a).** A detail row under the row, spanning every column from the drag handle on the table's `surf`, with no band and no rule between the two rows. It holds two columns. TRUST POLICY: `mode`, `required types`, a `layer root` row where one is stored, then one entry per requirement, set off by hairlines, or "No requirement is set.": "Requirement 0" (counted from zero), its role ("Covers the layer", "Required", or "Optional") and predicate, and each signer as a disclosure "Signer 0: acme/ops-skills · podium-attest.yml @ main" that opens to every member it names, with "(any source, any ref)" when the signer widens. Under mode `none` with listed types: "Required types have no effect while the mode is none." LAST CHECK: a FailureStatement with the time after the code, `attested commit` linked to the forge where the host is known, `dropped` with "N artifacts in the last cycle; a reingest lists each with its code.", then the next step `podium layer show` prints, as plain text. A step that names the mark reset carries "Reset the attestation mark" beside it, a text button in `link` with an underline, for a caller the reingest rule admits. A passed check reads "Passed · 3h ago"; an unchecked layer reads "No cycle has checked this layer." Under mode `none` a recorded check adds "No cycle updates this record while the mode is none." VISIBILITY appears only for a layer `--layer-path` bootstraps: the visibility in force with its source, and a waiting visibility "until a signed state is accepted".
- **Reingest result (25c, 25d).** The attestation part leads the result, above the stat cards: "Finished with attestation failures. 12 artifacts stored, 1 dropped." and each drop as "`id`: dropped." with a FailureStatement naming its requirement. Under warn a closing line reads "Under warn, the layer’s last check reports the layer step’s result." With no drops: "Passed the attestation checks. N artifacts stored. Each met the layer's trust policy." under require, and "No artifact was dropped for attestation. N artifacts stored. Under `warn` a failed check stores the artifact as failed, and the layer's last check states the result of the layer step." under warn. A layer under mode `none`, and a layer with an empty mode and no drops, show no attestation part. A reingest refused with an attestation code states the failure in the same form and that nothing was stored.
- **Phone (25e, 25f).** Where the table is narrower than its floor and the Trust column scrolls out of view behind the pinned actions, the mode and "Last check failed" repeat under the layer name. The repeat is hidden from assistive technology, which reads the Trust cell.
- **Follow after save.** After an update that requests a cycle, the panel re-reads the layer list every 500 ms, at most 8 times, until the layer's last check or last ingest moves, then reads the panel again. See CycleFollow in the inventory.

### 14. Trust section of the layer dialogs and the mark reset — 25g–25l

**Trust section (25g–25j).** Present in the register and update dialogs where the layer write rule admits the caller to the dialog's operation. In the update dialog it is also withheld from a caller who is no tenant admin when the stored layer's source is a local folder or a git repository on the file transport, because a policy change requests an ingest that re-reads that source. A TRUST legend over three groups:

- **Trust mode.** Three radios, drawn as in the Interactions table: `none` "nothing checked", `warn` "serve, mark failures", `require` "withhold failures". A registration, or a layer with no stored mode, opens with none chosen and the note "The mode is empty, so it resolves to the stricter of the tenant trust floor and the registry default."
- **Required types.** An All checkbox, set apart by a hairline, then one checkbox per first-class type and per other type the stored policy lists. All is checked when every type is, mixed when some are (25g), and clear when none are; it checks every type, or clears them when all are checked. The dialog sends the checked types in the order they are drawn.
- **Requirements.** The label carries a 24px InfoLink, the Usage page's ⓘ in `faint` (`ink` on hover and focus), that opens the requirements file format in a new tab; its accessible name ends "(opens in a new tab)". A monospace textarea takes the file `podium layer show <id> --requirements` writes; "Upload a file" reads a local file of at most 1 MiB. Under the field, one answer: "Valid. 1 requirement, 1 signer." in `okInk` with "The registry checks the signers’ instances, keys, and bindings and the tenant trust floor on save."; "No requirement." for an empty text; a rule the policy settles alone as a FailureStatement with `registry.invalid_argument`; text that is no requirements file as a sentence with no code; or the registry's refusal in the same form (25i). A refusal holds the submit until the policy changes. When the stored policy changed under the dialog, the section resets to it and states "The trust policy of this layer changed since the dialog read it. The section now shows the stored policy; make the change again."
- **Submit.** The update dialog's submit reads "Save and reingest" where the patch changes the policy as the registry compares it, "Save changes" where it carries no trust member, and "Save" where the dialog cannot derive the source binding. The register dialog keeps "Register layer".

**Reset the attestation mark (25k, 25l).** Opened from "Reset attestation mark" in the row menu and from the trust detail. A danger-tone confirmation titled "Reset the attestation mark of team-ops?": "**The next ingest accepts a signed state older than the one already accepted.** Do this only to roll the layer back on purpose. The audit log records the reset under your name." A git layer takes an optional "Accept from commit (optional, full hex)", refused unless it is 40 or 64 lowercase hexadecimal characters; any other source type states that it cannot name a commit. "Type team-ops to confirm" gates "Reset and reingest", which stays in the disabled danger tone until the typed ID matches exactly; a mismatch states "Type the layer ID to confirm the reset." in the foot. A freeze window offers the break-glass override inside the dialog, and the response is presented as a reingest result.

### 15. Trust — 26a, 26b

The admin page at `#/admin/trust`, backed by the trust floor read with the reader's identity. Read-only, titled "Trust", with no introduction.

- **FLOOR.** `mode` as a TrustModeMark, `required types`, and `signers`, each entry stacked under the label with the members it names. An empty floor reads "The tenant sets no floor."; an empty mode beside listed requirements reads "The floor sets no minimum mode."; no signer entries read "none listed, so the floor admits every signer". One link follows: "How an operator changes the floor", to the documentation for the `source` the read reports.
- **LAYERS THE FLOOR MAKES INVALID.** Each layer in response order, its ID in 14px mono, then each reason as a sentence followed by its constraint in 11.5px mono: "Mode none is below the floor’s warn. `below_floor`", "The floor requires mcp-server, which the policy does not list. `missing_required_type`", and so on. Positions are numbered from zero, which a closing line states. A layer whose trust policy the reader may change carries "Update policy", which opens the layer panel's update dialog in place. A layer whose ID breaks the layer ID rule carries no link and reads "This ID breaks the layer ID rule, so the registry serves nothing from this layer and takes no update of its policy. Unregister it with `podium layer unregister`." A declared layer carries "Declared in `registry.yaml`. Its policy is changed in its declaration there, which the registry applies at its next start." and no link. A bootstrapped layer adds the `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` statement. An empty list reads "The floor makes no layer's policy invalid."
- A refused or failed read is a FailureStatement with its code where the response carries one, and the page shows no floor and no layer.

### 16. Trust coverage — 26c, 26d

The page at `#/layers/coverage`, reached from "Trust coverage" in the layer panel header and headed by the breadcrumb "Layers / Trust coverage". Backed by the attestation coverage report with the caller's identity, so every count covers only what the caller can see; the layer list adds each layer's mode.

- **Figures.** Type on the page ground, 26px/600 numbers at `-0.02em` with 13.5px text in `sec`: "41% of visible artifacts verified", "5 failed, 1 of them a hook and 1 an MCP server", and "1 layer with mode none". The third is left out when the layer list fails or answers no layers.
- **Table.** Layer, Mode, Artifacts, Verified (a 96 × 6px bar of the share, `okInk` on a `b2` track with a 3px radius, and the count), Failed (the count in `danger`, then up to three failed IDs linked to the artifact viewer with their type, the hook and mcp-server types in `danger` at regular weight, and "Show N more" adding up to 50 at a time). A layer that failed nothing reads "none", or "not checked" where none of its artifacts was evaluated. Rows are ordered by risk: a failed hook or MCP server first, then ascending verified share, ties in report order, empty layers last. A layer the layer list does not include shows a dash with "The layer list does not include this layer." for assistive technology.
- The page waits up to one second for the layer list once the report has arrived, then draws without the Mode column and adds it when the list answers. A report that counts no artifact reads "No artifacts to count" with no figures and no table.

### 17. Serving layers — 27a–27r

Several layers can hold the same artifact ID. Each reader is served the copy of the topmost layer the reader can see, the serving layer, and the copies below it are overridden. Backed by the `layer` member of search results, domain rows, and `load_artifact`, the `overrides` member of `load_artifact`, and the `layer` parameter of a read.

**Address.** `#/artifact/<id>[@layer:<layer-ref>][@<version>][?tab=<tab>]`, as in `#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0?tab=attestations`.

- The ID and the version are percent-encoded, so each `@` and `:` they hold is an escape. Each literal `@` opens a part, and a part that begins with `layer:` is the layer part.
- The layer part is the layer ID as it is, which the layer ID rule limits to lowercase letters, digits, `-`, `_`, and `.`. It comes before the version part.
- `?tab=` names a tab other than Rendered: `frontmatter`, `source`, `resources`, `similarity`, or `attestations`. The text after the first `?tab=` is read before the rest of the address is split; a name that is no tab opens Rendered and the address is rewritten to it.
- An address with two layer parts, two version parts, a layer part after the version, an empty version, a layer part that is empty or breaks the layer ID rule, or an ID or a version that does not decode is malformed and opens the catalog.
- Opening a tab, the version control, and every control that leads to the latest version keep the layer part. A pin applies within one layer, so on a layer address the latest version is the latest version in that layer.
- The document title of a layer address is `<leaf> in <layer>`, as in `pay-invoice in acme-finance`. The "No such copy" card is the exception: its title is `No such copy · Podium`, which names no layer.

**Row mark (27a–27d).** `LayerMark` draws `from <layer>` in 12.5px mono in `meta`, with no box: after the type, version, outcome mark, and sensitivity on a search row and before "matched by meaning" (27a); and in the domain table's Artifact cell after the link and the outcome mark, 8px apart, before the curated and folded marks (27c). A row without `layer` draws no mark.

**Served-from line (27e, 27f).** On an address that names no layer, where `overrides` lists a layer, a 13px `sec` line under the title reads "Served from alice-personal. Overrides acme-finance, team-finance." Each overridden layer is a mono link to the address of its copy at its latest version. A layer with an empty ID reads "a layer with no ID", without a link. The rail's PROVENANCE `layer` row names the serving layer.

**Copy banner (27g–27j, 27q, 27r).** On an address that names a layer, the page makes a second read with no layer and no version to learn the serving layer, and draws an accent banner under the title where the two differ: "Reading the copy in acme-finance. You are served the copy in alice-personal." with "Go to your copy", a 12.5px/500 link to the address that names the ID alone, at the row's end. The row wraps; on a phone each sentence takes its own line. Nothing is drawn while the second read is pending or where the layers are the same. Where the second read fails, is refused, or names no layer, the banner reads "Reading the copy in acme-finance. The page could not determine which copy you are served." and keeps the link. A layer address draws no served-from line.

**No such copy (27k, 27l).** A `registry.not_found` answer to a layer address replaces the page with the error card: "NOT FOUND", "No such copy", "The registry holds no copy of finance/ap/pay-invoice in bob-private[ at version 1.0.0] that you can read.", the primary "Show the copy you are served", "Back to catalog", and the code line `registry.not_found`. The registry gives that answer for a layer that does not exist, one the reader cannot see, one that is soft-deleted, and one with no row of the ID that meets the pin, so the card is built from the address alone and the second read changes nothing on it. A hidden layer and a missing layer must look identical; nothing on the page may vary with which it is.

**Held page (27m, 27n).** A page that already shows the named layer's copy keeps it when the registry answers the read the address names with `registry.not_found`, and adds a danger banner: "The registry did not serve the copy in team-finance[ at version 1.0.0]." and "Still showing version 1.1.0." in `meta`, with "Show latest" where the address names a version. A banner ends with the padding it starts with: drawn without "Show latest", it closes the same 12px below "Still showing version 1.1.0." that stands above the title, and the last line keeps no paragraph margin under it. Every banner follows that rule. The older-version notice reads "Viewing v1.1.0 — not the latest." with "Go to v1.2.0" where the address names a version, and "Load the latest version" where it names none, which issues the read of the address on screen again and returns focus to the version control. These elements appear together, in this order: the title, the copy banner where the address's layer differs from the serving layer, the description, the refusal banner, the older-version notice, and the tabs. Any other failure of that read, such as `registry.unavailable`, gets the generic "The registry did not serve that version." state rather than the refusal banner. That state ends with one row of controls after "Still showing version 1.1.0.": "Try again", which issues the read again and returns focus to the version control, followed by "Show latest" where the address names a version. "Try again" is left out under an address that names no version where the older-version notice already offers "Load the latest version", and an error the registry marks as not retryable reads "Retrying does not clear this condition." in its place.

**Attestations under a layer address (27o, 27p).** The command names the copy on the page: `podium verify finance/ap/pay-invoice@layer:acme-finance`. It takes no version, and "The command checks the latest version, v1.2.0." names the latest version of that copy.

**Per-copy figures.** On a layer address the Similarity tab reads the overlap report with `layer`, and the rail's usage reads with `copy_layer` set to the address's layer. On a bare address the usage read waits for the page's response and uses its `layer`.

Every layer name these surfaces draw goes through BoundedValue: escaped, bounded to 96 characters with the whole name on its title, and isolated as its own bidirectional run.

### 18. Version picker — 28a–28h

Backed by `GET /v1/artifact_versions?id=&layer=&query=&cursor=`, the version list of one copy: newest first by ingest time, `latest`, `version_count`, and per version `version`, `ingested_at`, `deprecated`, and `attestation_outcome`, with `next_cursor` for the next page. It loads no artifact, so it counts no use.

**Combobox (28a, 28b).** The version badge in the header opens a 320px popover under it: a `VERSION` label, a mono text box with the placeholder "Filter or type a version", the list, and a footer. The list is read when the popover first opens, with the address's layer where the address names one and without it otherwise, and it is kept for the copy while the page stands. Rows are 34px, newest first, and the list scrolls past eight rows; reaching its end, by scrolling or by the arrow keys on the last row, reads the next page. A row holds a 12px column with a `ok` check on the version on screen, the version in mono (600 on the version on screen), a "latest" tag (`wash` fill, `cbd` border) on the response's `latest`, a "deprecated" tag (`bd` border, `meta` text), the row outcome mark without its focus stop, and the ingest time right-aligned in 11.5px mono `meta`. The active row takes the `wash` tint and a 2px `acc` bar at its leading edge, so the version on screen and the active row stay apart and can share a row. The footer states "27 versions" and "↵ opens v1.2.0".

**States (28c, 28d).** Typing reads the list with the text in `query` after a 200 ms pause, bolds the match in `link`, makes the row whose version equals the text active (the first row where none does, after reading every page of matches the equal row could lie on), and states "4 of 27 versions match". No match reads "No version matches. Press Enter to open 2.4.0 anyway." A read that fails or is refused, `registry.not_found` included, reads "The versions could not be read. Type a version and press Enter to open it." with no code, and Enter still opens the typed text; reopening the badge reads the list again. Enter pressed before the read of the typed text has answered waits for it, with the hint reading "Searching the versions…" in place of what Enter opens and the count left empty until the read answers (28g, 28h), then opens the equal row, the first match, or the typed text. A keystroke cancels the wait, an arrow key cancels it so the next Enter opens the chosen row, and closing the popover stops the search. The first read in flight reads "Reading the versions." The arrow keys move the active row, Enter opens it or the typed text where no row is drawn, and Escape closes the popover and returns focus to the badge. The chosen version opens in the address's layer with the open tab kept.

**Similarity on an older version (28e, 28f).** The overlap report describes the latest version of each copy. On a page whose address names another version, the Similarity tab opens with "These figures describe the latest version, v1.2.0. This page shows v1.0.0." and the rail section with "For the latest version, v1.2.0. This page shows v1.0.0.", each linking the latest version to its address with the layer and the open tab kept. While the read of the latest version is pending, or where it failed, they read "These figures describe the latest version of this copy." and "For the latest version of this copy." The latest version draws no note.

---

## Interactions

| Element | Behaviour |
|:--|:--|
| Rows and cards | Hover raises background one step toward `chip`; no transform, no shadow change |
| Buttons | Hover darkens the fill or border one step; active drops 1px |
| Focus | 1px `acc` border plus `0 0 0 3px rgba(255,164,36,.16)` ring on fields and buttons. A checkbox, a radio, an outcome mark, and an info link take a 2px `link` outline instead (offset 2px, and 0 on the info link), because the accent reaches only 2:1 on the light ground. The Verified only switch keeps a 2px `acc` outline. A region that scrolls a table sideways takes a 2px `link` ring set inside its own edge in place of the field ring, which a card clips and which is hard to find around a box the size of a table. A table region's ring is drawn by a frame that does not scroll, above the columns the layer table and the recoverable layers pin, so it stays whole at every scroll position. The regions are the domain table ("Artifacts of this domain"), the layer table ("Layers"), the recoverable layers ("Recoverable layers"), the coverage report ("Coverage by layer"), the usage tables ("Usage by layer" and "Usage by artifact"), and a table in a rendered body |
| Checkbox and radio | 15px, a 1.5px `controlBd` border on a transparent fill (5px radius, or round). Checked, and a mixed checkbox, take the `acc` fill behind an `onAcc` tick, dash, or 5px dot |
| Text caret | 1.5px `acc`, `blink 1.1s step-end infinite` |
| Spinner | 2–3px ring, `acc` top, `spin 900ms linear infinite` |
| Tree | Two levels eager; deeper levels load on expand; a restricted domain is listed but not enterable |
| Drag to reorder | Row lifts with an accent border and a 2px accent drop indicator; commits on drop; takes effect on the next read and does not trigger a reingest |
| Dialogs | Open over a scrim on the page they came from; esc and scrim click dismiss; destructive ones require typed confirmation |
| Palette | ⌘K opens, ↑↓ move, ⏎ opens, ⌘⏎ goes to full search, esc closes |
| Copy | Every CopyField has an explicit Copy button; never click-to-copy without an affordance. "Copied" in `okInk` shows beside the button for 2 s; "Not copied" in `danger` stays until the next press or until the button loses focus. The report's slot keeps its width, so nothing on the line moves. Beside a value the report follows the button; in the command box it precedes it, so the button sits at the box's top right |
| Tooltip | Opens on hover, keyboard focus, and tap; a keyboard press only opens it. Closes on Escape, a second tap, another mark's tooltip opening, its mark scrolling out of view under the top bar or past the bottom of the viewport, or when pointer and focus have both left. Never covers the top bar. One open at a time; a tooltip closed because another opened or its mark left the view opens again on the next hover or focus |
| Disclosures | The trust cell, a signer, and a requirement signer open in place with ▸ / ▾; a disclosure never navigates |

Prefers-reduced-motion should stop the caret blink and the spinner rotation; neither carries information the static form lacks.

## State the client owns

- **Identity** — anonymous / user / admin, resolved solely from what the request carries. Never inferred from what a domain returns.
- **Theme** — system / light / dark, persisted; `data-theme` on the root overrides `prefers-color-scheme`.
- **Read-only** — read from the marker on read responses, applied to every write control at once.
- **Per-surface** — loading, empty, error, forbidden. Every list and every rail section needs all four.
- **Palette** — open state, query, selected index, recent queries.
- **In-flight reingest** — per-layer status for the fan-out, since a page navigation abandons it.
- **Open tooltip** — at most one at a time, across every row on the page.
- **Cycle follow** — per updated layer, bounded to 8 reads, ended when the surface unmounts.

Two rules with teeth:

1. **Empty and filtered must be indistinguishable.** A domain assembled from your visible set carries no field saying filtering removed anything. Never hint that hidden artifacts exist.
2. **Not-found and not-permitted render identically.** A single-artifact load for something you may not see returns the same not-found error as something that does not exist, deliberately. Do not undo that.

## Components

88 components in `Podium UI Inventory.dc.html`, in both themes, with every state, beside the color tokens and the type scale. Section 07 of that file is a complete dependency table — build primitives first, then composites, then surfaces.

Rules the set depends on:

- One row component per entity. ArtifactRow and LayerRow cover the catalog entities; PaletteRow is ArtifactRow at palette density. A DataTable's other rows are plain cells over the shared column grid, and the DomainTable draws the domain page's artifacts that way, with the ArtifactRow marks in its Artifact cell.
- Badges take a tone, not a domain concept. Type, version, visibility, provenance, and error codes all reuse one badge.
- One feedback container. Banner carries tone and scope; PageBanner and InlineError are presets over it.
- Density is a prop, not a component.
- Every "N of M" is one ResultCount. Four surfaces report the same query differently the moment each formats its own.
- A result you must read is not a toast. Reingest returns rejections and conflicts that need action, so it resolves into a Modal.
- Nothing fetches. Components take data as props; a screen owns the request.
- Absent is a designed state, not blank space — description, keywords, version, score, sensitivity, relations, resources.
- Two scores, two marks. Similarity and word overlap each have their own color and number format (ScoreBar), and no list ranks one against the other.
- A mark states the registry's claim. The browser verifies nothing; a positive outcome names the registry, and the Attestations tab carries `podium verify` for a check on the reader's machine.
- Not checked is quiet in a list. Rows draw a mark for verified and failed and nothing for not checked; the page about one artifact says "Not checked" in words.
- Usage is extra, never in the way. It arrives from its own request after the page; placeholders while it loads, left out without an error if it fails.

## Assets

No image assets. The wordmark is inline SVG: a filled circle at `cx=36 cy=28 r=15` in `accD` over a `4,54 64×5` bar in `ink`, viewBox `4 13 64 46`, beside "PODIUM" in Anton, uppercase, `.03em`. Icons are inline SVG at 9–16px with 1.5–1.6px strokes: magnifier, chevron, arrows, plus a few text glyphs (✓ ✕ ↺ ⋮⋮ ▸ ↗ ↓).

Fonts load from Google Fonts: Space Grotesk 400–700, JetBrains Mono 400–700, Anton 400. Self-host them for an air-gapped registry.

## Not yet designed

Named so they are not mistaken for oversights: the update-layer form outside its Trust section; empty states for an empty domain, a search with no results, a registry with no layers, and an empty restore list; not-found and forbidden pages (the ErrorPage component exists, the screens do not); loading states for the browser, search, and layer list; the non-admin layer panel; the standalone deployment with no identity provider; browse-mode search with filters and no query; a surface over `GET /v1/scope/preview`; loading and error states for the overlap read, the Usage custom date range picker and its dark theme; the Trust page's refused read and its empty floor, the Trust coverage loading and empty states, and the mark reset's running, refused, and freeze-window states; and responsive behaviour below 1440px other than the phone boards.
