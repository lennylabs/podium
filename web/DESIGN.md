# Web UI design brief

Input for a UI design pass on Podium's web UI. It describes what the UI must
surface, the data behind each surface, and the states each surface has to
handle. It does not prescribe layout, visual treatment, or component structure,
which are the design pass's output.

The authority for what the UI does is the **Web UI** part of
`spec/13-deployment.md` §13.10, which is the section titled Standalone
Deployment and which covers the UI for both the standalone and the standard
topology. Where this brief and the spec disagree, the spec wins and this file is
the defect.

## How this brief sources its claims

This brief states design intent in its own words: which surfaces exist, what a
reader is trying to do, which states a screen has to handle, and what makes a
treatment right or wrong. It states no field name, field type, status code,
endpoint path, or response body of its own. For each of those it names the
authority that owns the fact and leaves the fact there.

The reason is that the brief does not own the API. A brief that restates a
surface it does not control goes stale as soon as that surface changes, and
review cannot keep it right, because nothing mechanical checks prose against a
response struct. Citing the owner removes the copy that can drift.

The authorities, in order of precedence: the Go source is what runs, meaning the
response structs under `pkg/registry/server/` and `pkg/store/`;
`docs/reference/http-api.md` is the client-facing reference; and the spec under
`spec/` states required behaviour. Where the Go source and a document disagree,
the Go source is what the UI receives, and this brief records the disagreement
rather than choosing between them.

## What the UI is for

A registry serves a catalog of artifacts: skills, contexts, and the other
first-class types. The CLI and the SDKs read that catalog for developers. The
web UI is the path for people who do not use a terminal. The Web UI part of
§13.10 names that audience as non-developer users, and it names them concretely
as analysts, prompt authors, and reviewers who want to browse the catalog without
installing the SDK or learning the CLI. It is also where layers are managed. The
layer-panel paragraph of §13.10 states who may do what there: an administrator
manages the registered layer list, and an ordinary user manages the layers that
user defined. The list read hands the panel the layers the caller may read on the
terms the §7.3.1 layer read visibility rule sets, which are the tenant's whole
list for a tenant admin and for every caller on a registry that authenticates
none, and the layers §4.6 admits otherwise. No response reports the caller's
role. The §7.3.4 posture read reports, per §7.3.1 operation, whether this
deployment's layer endpoints would admit this caller, which predicts a server
decision rather than reporting a grant. The panel therefore renders a §7.3.1
layer write control only where that read and the target's own class, stored
owner, source type, and stored filesystem path admit this caller, the §13.2.1
read-only marker then mutes whatever remains present, and a refusal an offered
write receives is still drawn on the row it was attempted from, because the
posture read reports a snapshot. The one marker it carries is
the ownership marker the layer-panel section below defines, which is a property
of a user-defined row rather than a rendering of the caller's role.

The registry process serves the UI on the same origin as the API it calls, from
the mount point §13.10 names under "Web UI" and
`internal/serverboot/serverboot.go` registers on the same mux as the `/v1`
routes. The mount is opt-in behind the `--web-ui` flag §13.10 describes, so a
design must not assume the UI is reachable on every registry. The UI has no
privileged access. §13.10 states that it talks to the registry's HTTP API as any
other consumer would, so a screen shows only what the caller is already entitled
to see, and a smaller catalog is a normal result rather than an error. §13.10
scopes its acquisition clause to the deployment where the browser flow is
disabled, and there the UI runs no acquisition flow of its own and resolves
identity solely from what the request carries. Where the browser flow is enabled
the registry runs the acquisition itself, and what that flow does is owned by
"The browser session" in `proposals/0013-build-the-13-10-web-ui.md`, which the
sign-in control rule in the state matrix below keys on.

## Current state

The UI had no design. A vanilla-JavaScript placeholder rendered the domain
browser, the search box, and the artifact viewer as unstyled text, and it carried
no layer panel. That placeholder was removed together with the markup and the
stylesheet it shipped with, and nothing was carried forward from it. Treat this
brief as a first design rather than a redesign.

## Constraints

- **React.** The SPA is being rewritten in React, so a build step is expected.
  `web/web.go` embeds the `web/` assets into the binary and
  `internal/serverboot/serverboot.go` serves them through a static file server,
  so the build output ships inside the binary and every screen is rendered in the
  browser. Assume no server-side rendering, which makes first paint, loading, and
  empty states the design's problem rather than the server's.
- **Same origin.** `internal/serverboot/serverboot.go` mounts the UI and the API
  on one mux, and the request chain in `pkg/registry/server/server.go` carries no
  cross-origin middleware. Every API call goes to the host that served the page,
  so the design can assume relative paths and browser-carried credentials, and it
  needs no configurable API base URL and no cross-origin fallback.
- **The registry may be reached directly or through a gateway.** §13.10 describes
  both deployments and resolves identity the same way in each, and the registry
  exposes no endpoint that reports which one is in front of it. The liveness and
  readiness responses report the serving state and nothing about the path the
  caller took (`HealthResponse` and `ReadyResponse` in
  `pkg/registry/server/server.go`, documented under Health in
  `docs/reference/http-api.md`). No screen may key on whether a gateway fronts
  the registry. One endpoint does report the deployment's identity posture and
  the caller's own resolved subject, and it is the posture read, whose fields are
  owned by "The posture read" in
  `proposals/0013-build-the-13-10-web-ui.md`. The application shell keys its
  authentication control on that read, under the sign-in control rule in the
  state matrix below. The catalog and the per-surface screens do not: each has to
  work without knowing how the caller was authenticated, and each reads the same
  whether the caller resolves to a person or to anonymous, with the scope of the
  catalog itself decided by the catalog-scope rule in the state matrix below.
- **Design tokens already exist.** `site/src/styles/tokens.css` is the token file
  the documentation site uses, and `.claude/rules/doc-diagram-style.md` binds
  every diagram class to the same file. The UI should inherit that vocabulary
  rather than introduce a second one. Read the file for what it carries: colours
  for surfaces, text, lines, and the accent, the font families, corner radii, and
  the site's page widths and gutters. It declares no type scale and no general
  spacing scale, so the design pass supplies those.
- **Both themes.** The token file resolves a theme in the order its header
  comment states: the light values are the default, an unconfigured visitor's
  `prefers-color-scheme` switches the palette, and a `data-theme` attribute on the
  root element overrides both. Every surface has to read in both themes, and a
  treatment that works on only one ground is wrong.
- **Content is user-authored and long.** The prose body of a manifest is markdown
  returned inline by `load_artifact`, and an artifact ID is its directory path
  under the registry root in a hierarchy that nests to arbitrary depth (spec §4.2
  in `spec/04-artifact-model.md`). The only bounds are the ingest-time size caps
  in §4.1, which are far above anything a layout can lean on. No layout should
  assume a short string, a short body, or a shallow identifier.

## The surfaces

### 1. Domain browser

The catalog is the domain hierarchy described in spec §4.2: directories are
domain paths and the leaves are artifact packages. This surface is the entry
point and the primary navigation, so it has to make a reader's position in that
hierarchy obvious at every level.

The surface is backed by two reads. The `load_domain` call documented in
`docs/reference/http-api.md` under Discovery, which takes the domain path and an
optional depth, gives the header and the subdomains. Its response schema is
`LoadDomainResponse` in `pkg/registry/server/server.go`. The domain listing,
`GET /v1/domain_artifacts` (§7.3.6, documented under Domain listing in the same
reference), gives the one table of the domain's artifacts. Its response schema is
`DomainListing` in `pkg/registry/core/domain_listing.go`. Read the requests and
the responses there; this brief does not restate them. What each part gives the
design:

| Part of a response | What it gives the design |
|:--|:--|
| the requested domain, echoed back | It always carries a value, so breadcrumbs can be rendered from the response alone. |
| the domain description | It is optional, so every domain header and every subdomain tile needs a treatment for a domain that arrives without one, and that treatment cannot be a blank gap where the text would have been. |
| the domain's keywords | Author-supplied and optional, so the header has to read as finished when a domain declares none. |
| the child domains | Always present and possibly empty, so a domain with no children still needs a treatment. The page draws them as tiles above the table on every domain page, in the order the response lists them. |
| the listing's two counts | `direct_count` and `subtree_count` count the domain's direct set and its subtree set, whatever the filter and the page. The header states them beside the domain name as "N here · M in all", or as one figure where they are equal, and the segmented control above the table states them again; where they are equal the page draws no control. |
| the listing's artifacts | One page of the set the address chooses, possibly empty, so a domain that is pure navigation needs its own state inside the table. The page reads 25 rows at a time, reads the next page as the reader scrolls to within a screen of the last row, and states how many of `matched` it shows. |

The `load_domain` response also carries a capped notable list and a rendering
note. The page draws neither: the table is where the domain's artifacts are
listed, and the listing is not capped, so the page has no trimmed listing to
continue past.

The registry root is addressed by the empty path, and §4.5.5 records that the
root carries no description and no author-curated entries. The browser therefore
needs a root state whose header cannot lean on a domain description, and it has
to read as the top of the hierarchy rather than as an empty domain. A root whose
read returns no subdomain and no artifact is the one state in which this surface
instructs the reader to register a layer, and that instruction is a claim about
the caller reading it. The browser states it only where the same §7.3.1
prediction the layer panel reads admits this caller on a registration, and it
states it unchanged where the identity posture read settled nothing, because an
unanswered read settles nothing about whether the registry resolved a caller.

Each child entry is a `DomainDescriptor` (`pkg/registry/server/server.go`). Its
comment records that an entry has a path, a display name, a description that may
be absent, and, when the call expands more than one level, its own nested child
tree. A tile carries no artifact count: the descriptor carries none, and a count
read from anywhere other than the child's own listing disagrees with the counts
the child's page states, which include imports and leave out unlisted folders.

Each row of the table is a `DomainListingEntry`
(`pkg/registry/core/domain_listing.go`): the latest version of the reader's
serving copy of one artifact. Most members are always present; `name`, `layer`,
`featured`, `folded_from`, `deprecated`, and `attestation_outcome` are omitted
when empty. Several carry design consequences:

- `domain` is the requested path in a listing of the direct set, and in a
  listing of the subtree set the domain that holds the artifact, which is not
  always its canonical home: an artifact a subdomain imports is held by the
  importing domain. Under "Including subdomains" the table draws a Domain column
  that states it relative to the page and states nothing for a row of the page's
  own domain.
- `featured` is true where the row's domain features the artifact, and
  `folded_from` names the subdomain that §4.5.5 folding collapsed the artifact
  from. Both are marks in the Artifact cell, after the link, the outcome mark,
  and "from <layer>". A folded row is not a direct child of the domain, and the
  mark is what says so.
- `attestation_outcome` is the outcome the registry serves for the version
  (§7.2). The Artifact cell draws the same mark the search results draw, beside
  the identifier rather than in a column of its own, because most rows of an
  unsigned catalog would leave such a column empty.
- `layer` is the reader's serving layer of the artifact (§4.6 *Same-ID
  copies*). Several layers can hold one artifact ID, so the cell states which
  copy its link opens as "from <layer>" in quiet mono with no box. A row without
  the member draws no mark. The name is the registry's, so it is drawn as its own
  bounded, escaped bidirectional run. The artifact's name takes its own width
  up to 32 characters, so a hyphenated name of normal length stays on one line
  beside the Domain column and a longer one breaks within that bound, and the
  layer mark wraps below it; the Description column takes the width the other columns
  leave and truncates within it.

Every column header orders the table by the listing's sort key for that column
in either direction, and the filter sends its text as the listing's `query`.
The registry orders and filters the whole set, so a change of the choice, the
order, or the filter reads the table from its first page with no cursor, and a
page read for the old query that is still in flight is dropped on its return.
The table grows as the reader scrolls: a sentinel under the last row, watched
with a root margin of one viewport, reads the next page with the response's
cursor when it comes within a screen of the viewport, and no control reads it.
A browser without IntersectionObserver runs the same check from passive scroll
and resize listeners.
One page is read at a time, and a line under the last row states the read in
flight. A failed next-page read is stated under the rows, which stay, with
"Try again", and the table does not read that page again on its own. Pressed
from the keyboard, "Try again" moves focus to the link of the first row its page
adds, or back to itself when the retry fails again, so the reader keeps their
place in the table. A first
page too short to fill the screen leaves the sentinel in reach, so the table
keeps reading until the sentinel leaves the margin or the list ends. When a page
adds rows, a polite live region announces the shown count, and "Showing N of M"
stays under the table. A refused or failed first read is stated in place of the
table as a sentence and its §6.10 code, and the tiles stay on the page.

The directory hierarchy nests to arbitrary depth, and one `load_domain` response
does not. The rendered subtree is capped by the configured depth ceiling and
trimmed further to fit the response budget, and a caller-supplied depth is
capped at the same ceiling (§4.5.5, with the rendering in
`pkg/registry/core/core.go`). The page reads two levels and draws one: a tile
opens its child's page, and "Including subdomains" lists every artifact below
the domain in the table.

### 2. Search

Search calls the registry's `search_artifacts` endpoint, whose path and full
argument list are documented in `docs/reference/http-api.md` and registered in
`pkg/registry/server/server.go`. §13.10 requires the UI's filters to be the same
ones the SDK and CLI offer, and it names them as type, scope, and tags. The
filter set is therefore fixed by the spec, and the design decides only how many
of them are visible at once and which are folded behind a control. Every argument is optional, so a request with no query text is a browse
over the filters, and the design needs a state for that as well as for a text
query. The endpoint also takes a result-count argument, which is what a "show
more" control would drive. A search issued before the reader submits a query,
while the reader is still typing, for a suggested spelling, or for more results
of a submitted search, sends `purpose=preview` in its `X-Podium-Client` header,
which the registry answers as any search and counts no usage search hit for.
The search the reader submits, by pressing Enter, handing the line from the
panel to the search page, or opening a search address, sends no purpose
(§8.7). The design therefore keeps the results on screen when a submission
re-reads a line the preview already answered.

The response envelope is `SearchResponse` in `pkg/registry/server/server.go`,
with a worked example under `search_artifacts` in `docs/reference/http-api.md`.
It carries the echoed query, a total match count, and the ranked results. Only
the match count is always present: the echoed query, the result list, and most
descriptor members are omitted when empty, so a search that matched nothing
returns no result list at all, and a browse call that passes filters without a
query gets no echo of what was asked. Every element the design leans on needs an
absent state as well as a populated one.

Each result is an `ArtifactDescriptor` (`pkg/registry/server/server.go`), filled
for search by `descriptorOf` in the same file. It gives the design the artifact's identity, a
short description, tags, a relevance score, an optional classification label, and
the artifact's frontmatter. Two of those drive design decisions:

- The relevance score is the lexical rank, and `pkg/registry/core/core.go` leaves
  it at zero for a result matched only by vector similarity, so some results
  arrive without one. Whether to expose the score, and how to treat a result that
  has none, is open.
- The classification label is omitted when the artifact declares none and is
  otherwise the row's own declared sensitivity (`ArtifactDescriptor.Sensitivity`,
  §4.7.4, with the values and their informational meaning in spec §4.3). It needs a treatment that reads as a property of
  the artifact rather than as an alert, and every screen showing it needs an
  unclassified state.

Each result carries the same attestation outcome member a domain table row carries,
and draws the same outcome mark after its version. It also carries the same
layer member, the reader's serving layer of the artifact, and draws the same
"from <layer>" mark. A verified outcome is a
16px shield holding a tick in the ok tone, and a failed outcome a shield
holding a cross followed by the word "Failed" in the danger tone, so the two
differ in shape and in text as well as in colour, and a failure stands out in
a list of verified rows while the common case stays quiet. The mark is a
control in the focus order whose name is the outcome. Its explanation is a
tooltip drawn by the page rather than the browser's title, which opens late,
never from the keyboard or on a phone, and states no accessible description:
it opens on hover, on focus, and on a tap. It closes on Escape, on a second
tap, when another mark's tooltip opens, when its mark scrolls out of view,
under the page's top bar or past the bottom of the viewport, and when the
pointer is over neither the mark nor the tooltip and the mark does not hold the
focus. One tooltip is open at a time, and an open tooltip never covers the top
bar. A tooltip closed because another opened or its mark left the view opens
again on the next hover or focus of its mark. The sentence under its bold head
is the mark's accessible description, with the head left out so the name is
not read twice. It is set against the viewport, so a list or a table that
clips its overflow does not clip it. The endpoint also takes an outcome filter
(§7.2, documented under `search_artifacts` in `docs/reference/http-api.md`),
which the surface offers as a "Verified only" switch beside the query field.
The filter runs in the registry before ranking and the cap, so the match count
counts only verified artifacts; hiding unverified rows on the page would state a
count that includes rows the reader cannot see. The switch is part of the search
the address names, as the filters are.

The match count is taken before the result cap truncates the list
(`SearchArtifacts` in `pkg/registry/core/core.go`). The cap and its default are
documented under `search_artifacts` in `docs/reference/http-api.md`, and its
maximum is fixed by the `search_artifacts` description in spec §5 of
`spec/05-meta-tools.md`. A search therefore commonly returns fewer results than
it matched. The design needs a way to express "showing N of M", and it needs the
recovery path §5 describes for the truncated case: narrowing with filters,
drilling into a subdomain, or running a more specific query.

### 3. Artifact viewer

The viewer reads the `load_artifact` endpoint, whose route and arguments are
registered in `pkg/registry/server/server.go` and documented in
`docs/reference/http-api.md`. The response is `LoadArtifactResponse` in the same
Go file. The parts of it that carry a design consequence:

| Part of the response | What it gives the design |
|:--|:--|
| identity | The artifact's ID, type, and version, always present. |
| provenance | A content hash of the loaded artifact, available for a provenance display. |
| the manifest body | Markdown, which spec §4.1 fixes for the manifest, rendered as a document rather than shown as source. The viewer therefore needs a rendered-markdown treatment covering headings, lists, code blocks, tables, and links. |
| the manifest frontmatter | A raw YAML block carried as text, per `LoadArtifactResponse`, which is the only authority that carries it for this call. The viewer presents it as a property table, which means the client parses that block first, so the design needs a treatment for a block that fails to parse and for an artifact that carries no frontmatter at all. |
| the authored skill file | Populated for a skill artifact and empty for every other type, and cleared when the manifest arrives by link instead of inline (`SkillRaw` for the first condition and `ManifestBodyURL` for the second, both in `pkg/registry/server/server.go`, with the clearing applied by `attachManifestBody` in the same file). An authored-file view is therefore available on some artifacts and absent on others, so it belongs in a treatment that can disappear without leaving a hole in the layout. |
| the serving layer | Naming the layer that served the artifact ties the viewer back to the layer panel, so the two surfaces use the same label for the same layer. The provenance rail names it. |
| the overridden layers | The visible layers below the serving one that hold the same ID, highest first (`overrides`, §7.2), absent when there are none and on a read that names a layer. Where it lists a layer on a page whose address names no layer, the line "Served from X. Overrides Y, Z." stands under the title, and each overridden layer links to the address of its copy. Most artifacts live in one layer, so the line is drawn only where the member lists one, and the rail names a single layer. |
| the sensitivity classification | Absent on unclassified artifacts and informational rather than enforced (spec §4.3), so the treatment reads as a property of the artifact. The search result carries the same classification, so both surfaces use one treatment. |
| the inline resources | The bundled files delivered with the response. The values are not always readable text: one binary file forces the whole inline set into base64 and the response says so through a companion flag, so the viewer needs a treatment for a resource it cannot render as text. |
| the fetched resources | The bundled files the client retrieves from object storage instead. Each entry is a reference object rather than a bare link, carrying the size and the content type alongside the URL (`LargeResourceLink` in `pkg/registry/server/server.go`, whose comment records that the URL's authentication model differs by object-store backend), so the viewer can show a file's size and kind before any fetch and needs a state for a fetch that fails. |

**Copies in several layers.** The viewer's address can name one layer's copy,
`#/artifact/<id>@layer:<layer-ref>@<version>` (§13.10), with the layer in the
§4.2 canonical encoding that `pkg/version/reference.go` writes and
`web/ui/src/layerref.ts` mirrors, and a malformed address opens the catalog.
Every read of that page names the layer, and a pin applies within one layer
(§4.7.6), so the version control and the older-version notice stay in it. A
response to a read that names a layer carries no `overrides`, so the viewer
learns the reader's serving layer from a second read beside it, with no layer
and no version, and draws a banner where the two differ: "Reading the copy in
team-finance. You are served the copy in alice-personal." with a link to the
reader's copy. Such a page draws no served-from line, even when it holds an
earlier answer to a bare read that carried `overrides`, because the banner
states the serving layer there. The banner waits for that read, and where the read fails or
names no layer it states that the served copy could not be determined. The
registry answers a layer that does not exist, one the reader cannot see, one
soft-deleted, and one with no version meeting the pin with the same
`registry.not_found`, so the page draws one "No such copy" message from the
address alone, and the second read changes none of it (§4.6 *What a caller
learns about other layers*). A page that already shows that layer's copy keeps
it and states that the registry did not serve the copy the address names. A
control that leads to the latest version drops the pin, and on a page held
under an address that names no version, whether it names a layer or not, the
address on screen is already the latest version's address. There the refusal
banner offers no such control, and the older-version notice offers "Load the
latest version", which issues the read of the address on screen again, so the
notice keeps a control that opens the latest version as §13.10 asks. The
Similarity tab and the rail's usage figures read the copy on the page: the
overlap report with `layer` where the address names one, and the usage report
with `copy_layer` set to the address's layer or to the layer of the response
that served a bare address. The viewer has no layer picker. The served-from
line and the banner lead from one copy to another.

**The version control.** The version badge in the header discloses an ARIA
combobox over the versions of the copy on screen (§13.10), which the version
list read serves (`GET /v1/artifact_versions`, §7.3.6, documented under
"Version list" in `docs/reference/http-api.md`, with the handler
`handleArtifactVersions` in `pkg/registry/server/artifact_versions.go` and the
response `VersionList` in `pkg/registry/core/version_list.go`). The control
lives in `web/ui/src/surfaces/VersionPicker.tsx`, and its reads in
`web/ui/src/surfaces/versionreads.ts`, where each typed text's read is unread,
loading, partial, complete, or failed, and an aborted page returns the read to
the state it held before that page, so an aborted first page leaves the text
unread. Only a complete read, or a partial one that holds the row equal to the
text, decides the active row. It reads the list with the
address's layer, or with none on an address that names none, when the reader
first opens it, because most readers never do, and it keeps what it read for the
copy while the page stands. The list is newest first in the order of the read,
scrolls past eight rows, and reads the next page with the cursor at its end,
whether the reader scrolls there or the arrow keys reach the last row. A row
states the version, a "latest" tag on the response's `latest`, a "deprecated"
tag, the outcome mark of the search results without its focus stop, and the
ingest time. The version on screen carries a check in its own column and a
heavier version, and the active row carries the wash tint and the accent bar
the command palette's rows carry, so the two marks stay apart and can share a
row. Typing reads the list with the text in `query` once the reader pauses for
200 ms, emphasizes the match in each row, and makes the row whose version
equals the text active, or the first row where none does. The search asks
for pages of 200 and reads on, with no bound, until it holds the equal row or
the matches run out, and a change of the text aborts the search of the old
text. Until the search finishes, the list is the held rows that contain the
text. Enter pressed then opens a held row that equals the text, or a row the
arrow keys chose, at once; otherwise it starts the search without waiting out
the pause, waits for it, and opens the equal row, the first match, or, where
the read fails or nothing matches, the typed text. While it waits, the hint
reads "Searching the versions…" and names no row. A keystroke cancels the wait,
so it opens nothing for text the reader has changed, and an aborted search
opens nothing. An arrow key cancels the wait as well, and the next Enter opens
the row the reader chose. Closing the popover stops the search. The footer states the count of
the unfiltered read and, while text is typed, the count that matches. Enter
opens the active row, or the typed text where no row is drawn, and a read that
fails or is refused, `registry.not_found` included, states that the versions
could not be read and leaves the typed text openable, so the list's answer
changes nothing else on the page. A failed read is read again when the badge
opens the list again. The popover opens under the badge and shifts left where
it would run past the viewport, placed in page coordinates before its text box
takes the focus without scrolling, so it keeps the page's 16px gutter at every
width and the page never pans sideways, and a change of the page's address, such as a
step back to another version, closes it and stops its search.

**Similarity of an older version.** The overlap report describes the latest
version of each copy, so on a page whose address names another version the
Similarity tab and the rail's similarity section state that their figures
describe the latest version, name it and the version on screen, and link to the
latest version's address with the layer and the open tab kept. While the read of
the latest version is pending, or where it failed, the note names no version.

§13.10 also requires links to dependent artifacts (§4.7.3), so an artifact is a
node in a graph and the viewer is where that graph becomes navigable. Those
edges are served by their own endpoint rather than by the artifact response
(`handleDependents` in `pkg/registry/server/server.go`), so the graph arrives on a
second request and the design needs a state for an artifact that has no edges.

The attestation members, `package_digest`, and the outcome the registry serves
are drawn in an Attestations tab beside the other tabs, and the rail keeps a
short Authorship section that links to it. The tab has the content column's
width, so a key identifier and the package digest are drawn whole, and a
predicate type URI is drawn up to the 96-character bound every served value
takes, and the rail states only what a reader scans for: the outcome,
one line naming the signer or the failure, and the link. The address names the
open tab after the version, so a link opens the tab, and a move to another
version keeps it. A tab change replaces the history entry and is not the
entry of a surface, so focus stays on the tab and nothing is announced, and an
address naming a tab the page does not show is rewritten to the tab shown. The
tab strip scrolls inside itself where it is wider than the column, and the
open tab is scrolled into view, again after a move to another artifact or
version. The strip leaves room for the tabs' focus ring. The tab is present
under every outcome and states "Not checked" alone for an unchecked version,
and the rail then carries no link.
The tab leads with the outcome and the layer whose policy it was checked
against, lists each attestation with its type, verdict, signed time, and bundle
download, draws a key signer as a "signing key" row and a certificate signer as
a disclosure of its issuer and identity, and closes with the package digest
and the `podium verify` command in a box with its copy control at the top
right. Every signer identity and predicate type either place draws is escaped,
bounded, and isolated, as on the layer panel's trust detail. The browser
verifies nothing, so the verified outcome names the registry as the party that
verified it.

Three cases the design must handle explicitly. The first is an artifact whose body
arrives as a presigned URL with the inline body empty, which the registry does for
a document above the inline cutoff (`attachManifestBody` in
`pkg/registry/server/server.go`, described under `load_artifact` in
`docs/reference/http-api.md`). The viewer has nothing to render until that fetch
completes, so it needs a loading state and a failure state for the body itself.
The second is an artifact carrying resources of both kinds at once. The registry
splits the bundled files one by one (`attachResources` in the same file), so a
single artifact can present inline files beside fetched files, and the resource
list has to read as one list rather than as two.

The third is a response that yields no frontmatter pairs to render. The treatment
covers the state rather than branching per producer: the property table is omitted entirely, with no header
standing over an empty table and no placeholder row, and the rest of the viewer
reads as a finished document rather than as a partial load. That treatment is
distinct from the one for a frontmatter block that fails to parse, which is a
defect the reader is told about. The producer known today is a non-skill artifact
response whose frontmatter is cleared because the manifest arrives by link
instead of inline. The response structs in `pkg/registry/server/server.go` own
it.

### 4. Layer panel

The catalog is assembled from layers, and spec §4.6 defines what a layer is: one
source and one visibility declaration, composed in precedence order. This is the
only surface with write operations. Its rows are the rows the caller may read
under §7.3.1, and its per-row rendering differs by layer class and by ownership
rather than by the caller's role, because no response reports the caller's role.
The §7.3.4 posture read reports instead, per §7.3.1 operation, whether this
deployment's layer endpoints would admit this caller, which predicts a server
decision rather than reporting a grant, and every write control on a row is
rendered from that prediction together with the row's own fields.

A layer record identifies its source, records when it was last ingested, carries
an order value that sets its precedence, and declares who can see it. Spec §7.3.1
fixes the layer object's member names, and §7.2.1 makes them lower snake_case, so
the response example in `docs/reference/http-api.md` and the JSON tags on
`server.LayerObject` (`pkg/registry/server/layers.go`) agree. Those tags are the
tags of the embedded `store.LayerConfig` (`pkg/store/store.go`) and
`repo_credential`, which no store field holds because the registry reads it from
the registered value. `server.LayerObject` is the one enumeration of the field
list, and the design reads it there rather than from a copy in this brief. The
webhook secret and the tenant identifier are both absent from the object. The
following properties of the record drive design work.

- **Source.** The built-in source types are a git repository and a local
  filesystem path, listed under "Source types" in spec §4.6, and each carries a
  different set of source details to display. The type is pluggable through the
  `LayerSourceProvider` extension point, so the panel must render a source type
  the design has not seen without breaking.
- **Precedence.** The order value sets a layer's precedence within the tenant, and
  the direction is fixed by `store.LayerConfig.Order` with the composition rule in
  spec §4.6. Direction is the design risk: a list that reads top to bottom does
  not by itself tell a user which end wins, so the panel has to label the winning
  end rather than rely on position. On a phone that label wraps under the
  heading it qualifies rather than standing beside it in a narrow column.
- **Visibility.** Visibility is not a single choice. Spec §4.6 defines it as a set
  of independent grants that combine as a union, and `store.LayerConfig` mirrors
  them as separate members, so a layer can be organization-wide and group-scoped
  at the same time. The panel renders a combination rather than a single badge, it
  stays readable when a layer names several groups or several users, and it needs
  a treatment for a layer with no grants at all. A layer matching on more than one
  axis is displayed as one marker per matching axis, rendered together in a fixed
  axis order rather than collapsed into a single-valued label, so two layers
  carrying the same grants read identically and no axis is dropped to make room.
  Where an axis names more members than the row can hold, the treatment summarises
  the overflow within that axis rather than hiding the axis. Spec §4.6 fixes a user-defined
  layer's visibility at registration and forbids widening it, so that case is
  displayed rather than edited.
- **Trust.** Spec §4.7.11 gives each layer a trust policy and an attestation
  record, and §13.10 lists what the panel shows of them. The Trust column holds
  the mode alone, as mono text with a state dot, and a failed last check as one
  line of danger-toned text with the code on its title. The cell opens a trust
  detail under the row with the policy, the last check, and the pending
  visibility of a `--layer-path` layer. Only an outcome badge carries a fill, so
  a column of modes reads as text rather than as a column of pills, and a
  failure is a sentence first with its code under it, linked to the
  troubleshooting page. The next step is the text `podium layer show` prints.
  The table keeps its column widths and scrolls sideways below them, so on a
  phone the Trust column sits behind the pinned actions. There the row repeats
  the mode and a failed check under the layer name, drawn for the eye alone,
  because the Trust cell stays in the reading order at every width.
  The register and edit dialogs carry a Trust section with the same marks:
  radios for the mode, each with one line of help, drawn from the accent token
  as the checkboxes are and centred on the mode's line, a row of type
  checkboxes led by an All box that is checked, mixed, or clear from the types
  after it, and a monospaced requirements field with its answer under it and,
  beside its label, the Usage page's ⓘ as a link to the documentation of the
  format, which opens a new tab and says so to assistive technology. An
  unchecked box or radio and a focus mark reach 3:1 against the ground in both
  themes. The All box is no type, so the list a
  write sends is the checked types in the order they draw. A valid file reads
  in the ok tone with its counts, and a refused one as the failure sentence
  with its code under it, so the section draws no box of its own beyond its
  inputs, and the Visibility group of either dialog draws none either.
  A policy change requests an ingest cycle the registry runs after it answers
  the update, so the panel reads its rows again until the layer's last check or
  last ingest moves, within a bound of a few seconds, and the row states the
  cycle the update started rather than the one before it.

Every operation below runs against the layer-management endpoints the CLI already
drives, registered in `LayerEndpoint.Handler` (`pkg/registry/server/layers.go`)
and documented under "Layer management" in `docs/reference/http-api.md`. The
consequence for the design is that the web UI adds no capability the CLI lacks, so
any state the CLI can reach is a state the panel must render.

- **Register** a layer. Registering a git-backed layer returns a webhook URL and
  an HMAC secret, and that is the only response that carries the secret:
  `store.LayerConfig` redacts it everywhere else, and the register response
  includes it only on registration and on a secret rotation
  (`pkg/registry/server/layers.go`). Registering a local-path layer returns
  neither, so the reveal is a conditional part of the flow. The one-time reveal is
  a specific design problem: it must be copyable, it must be clearly
  unrecoverable, and it must not be mistaken for persistent content. A copy
  control reports a copy beside itself for two seconds and then returns to
  rest, holding the report's place so nothing beside it moves, because a report
  that stood until the page changed read as a property of the value. A failed
  copy asks the reader to copy the value by hand, so it stands until the next
  press or until the control loses focus. On a git
  source the form takes an optional username and a write-only token apart from the
  repository URL. The token field is masked and never prefilled, and no response
  returns either value.
- **Update** a layer. The update is a partial patch, and the fields it accepts are
  listed under "Update a layer" in `docs/reference/http-api.md`, against the
  handler in `pkg/registry/server/layers.go`. Requesting a webhook-secret rotation
  returns the new secret once, on the same terms as registration, so the reveal
  treatment is reused here, and only a git source carries a secret, so the
  rotation control needs an absent or disabled state on a local layer. On a
  user-defined layer the registry refuses a patch asserting the owner or a
  visibility field with `400 registry.invalid_argument` carrying
  `details.constraint: "immutable_visibility"`, so the form must not offer
  controls for values it cannot change. On an admin-defined layer the endpoint
  withdraws a visibility member as well as grants one, so the form offers a
  control for every visibility axis and a member list whose entries are removable.
  On a git layer whose record carries `repo_credential` the update takes a new
  username and token, and, where the member is true, removes the stored
  credential. The registry carries the member only on a layer whose update takes a
  credential, so the form offers no credential field on any other layer and keeps
  no rule of its own about which repository takes one. The member reports whether
  a credential is stored and never its value. The panel marks a layer that holds
  one, and a token entered without a username keeps the stored username.
- **Reingest** a layer. The registry runs the whole ingest pipeline inside the
  request and answers with a summary of what the snapshot accepted, what it
  rejected, and what it conflicted on (`POST /v1/layers/reingest` in
  `docs/reference/http-api.md`, served by the reingest handler in
  `pkg/registry/server/layers.go`). The call carries no job identifier and no
  progress channel, so the design problem is a single request that can stay open
  for a long time, followed by a result summary the user has to read and act on.
- **Unregister** a layer. The artifacts leave every caller's effective view
  immediately, and the layer and its artifacts are soft-deleted and recoverable
  for a retention window through the restore endpoint (spec §11 layer-lifecycle
  tests, the §8.4 retention table, and the "Unregister" and "List soft-deleted
  layers and restore" sections of `docs/reference/http-api.md`). The confirmation
  treatment has to convey both halves: the removal is visible to everyone at once,
  and it is recoverable rather than final. The panel also needs a surface for what
  is still recoverable, because an unregistered layer has not been erased.
- **Reorder** layers, which changes the order the effective view is composed in
  (spec §4.6, "Composition order"). Several layers can carry the same artifact
  ID: each stores its own copy, and each caller is served the copy of the
  highest-precedence layer it can see that holds the ID (spec §4.6, "Same-ID
  copies"). The order therefore decides which copy a caller is served, and it
  orders `DOMAIN.md` merging, which is why the control has to show the
  resulting order rather than treat the list as unordered.

Roles differ. An administrator manages every layer in the tenant, which is the
panel §13.10 describes, because a tenant admin is authorized on both layer
classes under the layer-write authorization rule stated in "The layer-ownership
defect" in `proposals/0013-build-the-13-10-web-ui.md`. An ordinary user manages
their own user-defined layers and is capped at a configurable number of them
(spec §7.3.1, with the enforced default in `pkg/registry/server/layers.go`). The
registry refuses a registration past the cap with an error carrying the limit and
the caller's current count, so the panel renders that refusal where the user
creates a layer rather than as a generic failure.

Two properties of the shipped API decide how far the panel can lean on that role
split. The first is the read. The layer list reports what the caller may read: a
tenant admin and every caller on a registry that authenticates none receive the
tenant's whole list, any other caller who resolves a verified subject receives
the layers §4.6 admits, and a caller who resolves no subject receives none. The
panel's role split is presentation over whichever list the server returns. That
statement is owned by the §7.3.1 layer read visibility rule.

A caller whose credential fails verification is refused rather than narrowed. The
read answers the §6.10 envelope that credential already receives elsewhere, and
the panel renders its refusal band in place of its table, naming the code and the
envelope's `suggested_action`. The band offers no retry, because the registry
marks none of those codes retryable. The way back belongs to the shell: the same
credential refuses the shell's own catalog read, so the layers route renders the
refused-read banner with its retry, or the ended-session banner with its recovery
control where the posture read resolved a subject, above the panel it keeps
mounted.

The second is the write. Each write is authorized per layer, under the
layer-write authorization rule stated under "The layer-ownership defect" in
`proposals/0013-build-the-13-10-web-ui.md`: an operation
on a user-defined layer is authorized to that layer's owner or to a tenant
admin, an operation on an admin-defined layer is authorized to a tenant admin
alone, and the rule covers register, unregister, update, restore, reorder, and
reingest. The panel therefore treats creating a layer under an unused ID and
re-registering an existing ID as different authorization cases, which that rule
decides. The rule is live only where the deployment both configures an identity
provider and does not run in public mode, which is the liveness condition that
rule carries. A registry that configures no identity provider and does not run
in public mode admits every one of the panel's writes, and the role split is
presentation there as well, which covers the standalone registry that
authenticates no caller. A registry in public mode admits a layer write or an
erasure only from a request that carries the operator token (§13.10). The
browser sends no such header, so the posture read reports that the caller may
not manage layers, and the panel offers no layer control there: it draws no
register, reingest, update, unregister, or restore control and no reorder
handle. Where the rule is live, a registration under
one of the recoverable IDs the panel's restore surface lists is authorized on the
same terms as any other write against that stored layer, so the recovery window
is not a window in which an unauthorized caller can take the ID over, while a
caller that rule does authorize on the stored layer may register under it. The
design consequence is that the panel can now receive a refusal
from a write it would otherwise have assumed would succeed, including on a layer
its own role split presented as the caller's to manage. It presents that refusal
rather than treating it as a failure of the page.

The panel's ownership marker carries only what that rule makes an ownership
fact, which is why it applies to a user-defined row alone. On a user-defined row
the marker is a comparison of the row's stored owner against the caller's own
subject, and the posture read reports a subject only where one resolves. Where
it resolves none the comparison has no left-hand side, so such a row carries no
ownership marker. On an admin-defined row the same rule authorizes a tenant
admin alone, whatever the stored owner names, because that owner is supplied by
the caller who registered or patched the layer and names no authorized subject.
An admin-defined row therefore carries no ownership marker on any value of that
field, and the panel presents the stored owner as the field it is rather than as
a statement about who may write it. Whether the panel's
writes are admitted is decided on a different axis: the liveness condition above
is a property of the deployment's configuration rather than of whether this
caller resolved a subject. Where the registry configures no identity provider or
runs in public mode, the write rule is not live, the panel holds the tenant's
whole list, and no row carries an ownership marker because no subject resolves.
A registry that configures no identity provider refuses none of the panel's
writes. A registry in public mode refuses every layer write that carries no
operator token, and the panel offers none of them. Where the registry configures an identity provider and does
not run in public mode, the rule is live and the read has three arms under
§7.3.1: a caller holding the tenant `admin` role reads the tenant's whole list,
any other caller who resolves a verified subject reads the layers §4.6 admits,
and a caller who resolves no subject reads no layers. A caller who resolves a
subject is offered a write control on a row it can see only where the §7.3.4
posture read and that row's own class, stored owner, source type, and stored
filesystem path admit it, and an offered write that comes back refused is drawn
on the row it was attempted from, because the posture read reports a snapshot. A
caller who resolves no subject stands on the panel's empty state with no row to
mark and no write to attempt. On a deployment configuring an identity provider
that empty state reports that the registry resolved no caller for this page,
while a deployment that authenticates none keeps "Register a layer to bring its
artifacts into the catalog."

Whether an anonymous caller sees the panel is a UI decision, while what the panel
holds is decided by the read: the tenant's whole list for a tenant admin and on a
registry that authenticates no caller, the layers §4.6 admits for any other
caller who resolves a verified subject, and no rows for a caller who resolves
none. A standalone deployment configures no identity provider, treats the local
operator as the administrator (§13.10, with the admin-authorization wiring in
`internal/serverboot/serverboot.go`), and keeps the panel available holding the
tenant's whole list, where nobody authenticates and the panel is the point.

### 5. Similarity

The rules for this surface are owned by the Similarity bullet of the Web UI part
of §13.10: what the surface reads and with whose identity, who is offered it,
what the similarity page lists, how the artifact viewer shows one artifact's
overlap, the range and the starting value of the threshold control, the
separation of the two scores, the presentation when the semantic check is off,
and the absence of a rebuild control. This brief does not restate them. The
surface is numbered after the layer panel because it was added after the other
four, and the numbers carry no order of their own.

The surface reads the catalog overlap report. Its route, its two optional
parameters, and its response are documented under "Catalog overlap report" in
`docs/reference/http-api.md`, the handler is `handleOverlap` in
`pkg/registry/server/overlap.go`, and the response schema is `OverlapReport` in
`pkg/registry/core/overlap_report.go`, which also defines the meaning of each
score. What each part of the response gives the design:

| Part of the response | What it gives the design |
|:--|:--|
| the semantic check's state, with the threshold the read applied | The state decides whether the threshold control and the semantic score appear at all. The applied threshold is where the control starts, and it is absent when the check is off, so nothing on the surface can lean on a threshold there. The model identifier and the computed and total counts beside it describe the report rather than any artifact, and §13.10 gives the surface no use for them. |
| the diagnostics | One per check per artifact, ordered by artifact, so an artifact with overlap of both kinds arrives as two entries that the page combines into one. The description-length check arrives in the same list and belongs to the viewer alone. Every entry carries the artifact's description, type, and serving layer, so the surface names an artifact without loading it. |
| the peers of an overlap diagnostic | Structured entries listing every peer the message names, each with the score of the check that produced it. A peer reached by both checks is one row carrying two scores, and only a semantic peer carries the time its score was computed, so a row needs an absent treatment for either score and for that time. |
| the message | Prose the registry writes for the diagnostic. It is shown verbatim and never parsed, because the peers already carry what a parser would extract. |

Two properties of the report carry design consequences. The report names only
artifacts the caller can see, and a read restricted to one artifact the caller
cannot see answers the same empty report as a read for an artifact with no
overlap, so the viewer's treatment for "nothing overlaps" is also its treatment
for a hidden or unknown identifier. The threshold filters only the semantic
peers, so a word-overlap entry stays listed at any setting, and the page's empty
state at a high threshold names the threshold rather than claiming the catalog
has no overlap.

The surface carries no write. Its one request can fail like any other read, with
the envelope described under Errors below. The page renders that failure in
place of its list. The viewer renders it inside the Similarity tab and the
rail's similarity section alone, because the artifact's own response already
arrived and the rest of the viewer stays usable.

### 6. Usage

The rules for this surface are owned by the Usage bullet of the Web UI part of
§13.10: what the surface reads and with whose identity, who is offered it, what
the usage page shows, where the last 30 days of each artifact's counts appear,
how a client or harness the request did not provide is named, and what a failed read
does in each place. This brief does not restate them. The surface is numbered
after Similarity because it was added after it, and the numbers carry no order
of their own.

The surface names the report's loads **on-demand loads** and its syncs
**preloads**, and keeps **search hits**. A preload is written into a workspace
ahead of time by `podium sync`, and the harness then reads the local copy, which
the registry never sees; the names state that difference, and each label's
tooltip states the definition. The two stat tiles carry the definition behind an
ⓘ beside the label, which opens on hover, on keyboard focus, and on a press, so
a touch reader can read it. A figure that sums both is named **all loads**.
The API, the CLI, and the documentation keep the names loads and syncs, and
`usageHints` in `web/ui/src/usage.ts` holds the UI's wording.

The surface reads the usage report. Its routes, its parameters, and its response
are documented under "Usage report" in `docs/reference/http-api.md`, the handler
is `handleUsage` in `pkg/registry/server/usage.go`, and the response schema is
`UsageReport` in `pkg/registry/core/usage_report.go`. What each part of the
response gives the design:

| Part of the response | What it gives the design |
|:--|:--|
| the window and the served granularity | The days the figures cover. A long window coarsens a daily series to weeks or months, and the response names the granularity it served, so a chart labels its periods from the response rather than from the request. |
| `totals` | The catalog's loads, syncs, and search hits over the window, their breakdowns by client and by harness, and, when a granularity is requested, a series whose periods sum to the totals. |
| `layers` | One entry per layer the caller can see, including a layer with no counts, with the same figures. A layer's counts include artifacts it no longer serves, so they can exceed the sum of its listed artifacts. |
| `artifacts`, `artifact_count`, and `next_cursor` | One page of artifacts with their counts, type, serving layer, and last loaded and synced days, ordered by the requested sort. `artifact_count` is the length of the whole list and `next_cursor` reads the next page, so a table states its total and pages without loading the catalog. |

Three properties of the report carry design consequences. Every figure covers
only what the caller can see, and a hidden or unknown artifact answers the same
empty counts as an artifact nobody used, so the "no activity" treatment is also
the treatment for an artifact the caller cannot see. The ID filter, the type
filter, and the sort narrow and order the artifact list without changing
`totals` or `layers`, so the tiles and the breakdowns above a filtered table do
not move when the reader filters it. A cursor belongs to the sort and order it
was issued under, so changing either starts the table at its first page.

The surface carries no write. On the usage page a failed read renders the error
envelope described under Errors below in place of the figures. Everywhere else
the counts are extra: they arrive from their own request after the page, show
placeholders while it is in flight, and are left out without an error when it
fails, because the rest of the page already arrived and stays usable.

### 7. Trust coverage

The page answers one question per layer: how much of what the layer serves the
registry verified at ingest, and what failed. It hangs under the layer panel,
which links to it, and it is offered to every caller who can search, an
anonymous caller included.

The page reads the attestation coverage report. Its route and its response are
documented under "Attestation coverage" in `docs/reference/http-api.md`, the
handler is `handleAttestationCoverage` in
`pkg/registry/server/attestation_coverage.go`, and the response schema is
`AttestationCoverage` in `pkg/registry/core/attestation_coverage.go`. What each
part of the response gives the design:

| Part of the response | What it gives the design |
|:--|:--|
| `totals` | The catalog's counts by outcome, which the figures above the table state as a verified share, and per type, which is how the failed figure names the hooks and MCP servers among the failures. |
| `layers` | One entry per layer the caller can see, in precedence order, including a layer that counts nothing. The page orders them by risk instead: a layer with a failed hook or MCP server first, then the lowest verified share, and a layer that counts nothing last. |
| `failed_artifacts` | The failed artifacts of a layer with their type, which the Failed column lists and links to the artifact viewer, where the failure is stated in full. |

The report carries no trust mode, so the Mode column and the "layers with mode
none" figure read the layer list the panel reads. That list answers no layers to
a caller who resolves no verified subject, and the page then draws neither
rather than a column of unknowns. The figure counts a stored mode of `none` and
not an empty mode, whose resolved mode no layer read reports.

The figures are type on the page ground rather than tiles, and the verified
share is a bar in the ok ink beside the count, with the count, the total, and
the share as its text alternative. A layer that failed nothing reads "none", and
one the registry evaluated nothing in reads "not checked", so a layer under mode
`none` does not read as one that passed. The counts include deprecated artifacts
and artifacts search does not list, so a layer's count can exceed what a search
returns for it; the page does not state this.

The surface carries no write. A failed read of the report renders the error
envelope in place of the figures and the table, and a failed read of the layer
list leaves the page without the modes. The page holds the table for the layer
list for a short bound once the report has arrived, so the table is usually
drawn once with its columns; a list that answers later adds the Mode column,
and a list that stalls never holds the counts back.

A Failed cell lists its first few artifacts, one per line, and a control lists
more in steps of a fixed size, because the report does not cap a layer's failed
artifacts. Each press moves focus to the first artifact it listed. On a narrow
screen the column keeps its own width and the table scrolls sideways inside its
region, so a row stays a few lines tall.

The layer panel's link to the page stands while the panel's layer list is
loading and where that read failed, because the page reads a report of its own.

### 8. Trust floor

The page and its navigation entry are titled Trust. The page answers two
questions for an administrator: what minimum the tenant trust floor sets on
every layer's trust policy, and which layers' policies that floor makes
invalid. It is read-only and carries no introduction under its title. An
operator sets the floor, and the page links to the documentation of how rather
than restating the procedure or offering a control that changes it.

The navigation carries an entry to the page only where the posture read reports
that the layer endpoints admit the caller on the admin arm, because that is the
arm on which the trust floor read admits a caller. A reader the read refuses,
which covers every reader in public mode, and a reader whose posture read did
not answer see no entry. A reader who opens the address directly is answered by
the read, and the page states the refusal.

The page reads the trust floor read. Its route and its response are documented
under "Read the trust floor" in `docs/reference/http-api.md`, and the handler
is `trustFloor` in `pkg/registry/server/layers_trust_floor.go`. What each part
of the response gives the design:

| Part of the response | What it gives the design |
|:--|:--|
| `source` | Which part of the documentation the page links for changing the floor: the tenant object for a tenant floor, the deployment setting for a deployment floor, and the section that covers both for a source the page does not know. |
| The floor members | The mode, the required types, and the signer entries, each entry stated by the members it names. An empty mode with empty lists is no floor, and an empty mode beside a list is a floor that sets no minimum mode, which is a different statement from the `default` an empty layer mode reads as. |
| `layers_invalid_under_floor` | One entry per layer in the order of the response, with every reason. Each reason is a sentence in the reader's terms followed by its constraint in the quieter mono of a code line. |
| `declared` | A declared layer's policy is changed in `registry.yaml` and applied at the next start, so it carries that statement and no control. |

The layer list adds what the layer panel's update rule reads for each listed
layer: its class, its stored owner, its source type, and its path. A listed
layer that is not declared carries an "Update policy" control where the panel
would render that layer's Edit control, and the control opens the panel's edit
dialog over the page. The dialog stands at the page's level rather than inside
the entry, because an update that meets the floor takes the layer off the list
when the page reads again, and the dialog can hold a rotated webhook secret it
shows once. A layer the list does not return, and every layer while the list is
in flight or where it failed, carries no control. The list also reports a layer
that `--layer-path` bootstraps, and such a layer carries the statement that the
requirements file, where one is set, gives it its requirements again at each
start.

Every value from the response is drawn as its own bidirectional run, with its
control characters escaped and its length bounded, as on the layer panel's
trust detail. The floor and the list sit side by side on a wide screen and
stack on a phone. Structure comes from type, spacing, and hairlines: nothing on
the page is boxed, and a failure is a sentence followed by its code.

A refused or failed read is a sentence followed by its code where the response
carried an error envelope, and the page then shows no floor and no layer. A
refusal is stated as a refusal rather than concealed as a not-found, because
the page names no artifact. A failure that carried no envelope is stated by its
status, and a read that did not reach the registry carries no code.

## The state matrix

Most of the design work is here rather than in the happy path.

**Identity states.** The UI has these. The anonymous state and the authenticated
state are told apart by whether the posture read resolves a subject for the
caller. No response reports the caller's role. The §7.3.4 posture read reports
per §7.3.1 operation whether this deployment's layer endpoints would admit this
caller, which predicts a server decision rather than reporting a grant, and the
page renders its layer write controls from that prediction. A read that does not
answer holds every member of that prediction false, so the page renders neither
authentication control and no layer write control, and a reader recovers the
controls by reloading the document.

1. **Anonymous.** The posture read resolves no subject, so the caller browses
   without an identity (§13.10 on web-UI authentication, with the visibility
   grants in §4.6). How much of the catalog that caller sees, and whether the
   catalog answers at all, are set by the catalog-scope rule below. Where the
   catalog read answers, nothing is broken and no error has occurred, so that
   view must not read as a failure: it is a legitimate browsing mode. Where the
   catalog read is refused because the caller's identity could not be verified,
   the refused arm of the catalog-scope rule governs instead.
2. **Authenticated user.** The effective view is the composition of every layer
   whose visibility declaration matches the caller's identity, which always
   includes the public layers (spec §4.6). The same user manages their own
   user-defined layers under §13.10 and §7.3.1, on the terms the layer-write
   authorization rule sets, which the layer panel above states.
3. **Administrator.** Manages every layer in the tenant, including the
   admin-defined layers an ordinary user cannot modify or unregister. Destructive
   operations are not exclusive to this role, since a user can unregister a layer
   they own. No response reports that the caller holds this role. The §7.3.4
   posture read reports whether this deployment's layer endpoints would admit
   this caller on the §4.7.2 admin arm, which is a prediction of a server
   decision rather than a report of a grant, and the list read hands the panel
   the layers the caller may read on the terms the §7.3.1 layer read visibility
   rule sets, which are the tenant's whole list for this role and for every
   caller on a registry that authenticates none. The panel renders a write
   control over the list it received only where that prediction and the row's
   own class, stored owner, source type, and stored filesystem path admit this
   caller, and it draws a refusal an offered write receives on the row the write
   was attempted from.

**The catalog-scope rule.** How much of the catalog an anonymous caller sees is a
property of the deployment, and the page reads it from the posture read rather
than assuming a public subset. The rule keys on that read's
`identity_provider_configured` and `public_mode`, both owned by "The posture
read" in `proposals/0013-build-the-13-10-web-ui.md`, and on whether the catalog
read answers at all.

- Where a catalog read is refused because the caller's identity could not be
  verified, that caller has no anonymous view of the catalog, and the page
  renders the refused state rather than an empty catalog or a filtered one.
  What a catalog read returns for a session the registry cannot verify is owned
  by the expiry-signal rule under "The browser session" in
  `proposals/0013-build-the-13-10-web-ui.md`, and the page reads it there rather
  than from this brief. A second deployment class reaches this same arm with no
  session involved. A registry whose identity provider verifies a runtime-signed
  token refuses every catalog call from a browser that holds none, because that
  verification runs ahead of the handler and a caller carrying no token fails it
  (`pkg/registry/server/identity_verify.go` and `pkg/identity/runtime.go` own
  that behaviour). A caller who never held a subject therefore reaches this arm
  as readily as one who did, and the posture read carries no field that separates
  such a deployment from one whose catalog read answers.
  This arm is ordered ahead of the two below, whether or not the
  posture read answered, so neither of them applies to such a refusal. Where a
  caller who had a subject sees that refusal, the transition it marks is the
  session expiry the expiry-signal rule under "The browser session" in the same
  proposal names, and that rule owns that transition alone. A catalog read that
  fails for any other reason, such as an unavailable registry or a server
  failure, is outside this rule and takes the surface's own error state under
  "Per-surface states" below.
- Where the catalog read answers, the anonymous view is the public subset when
  the posture read reports `identity_provider_configured` true and `public_mode`
  false. On every other combination of the two it is the whole catalog.
- Where the catalog read answers and the posture read does not, the page holds
  neither key. It presents what the catalog read returned, under the constraint
  the public-subset arm carries below, and it renders the anonymous presentation
  "The posture read" states for that arm.

That keying carries one named exception, and it is the only one. A registry
configured with an identity provider whose label the process does not recognise
installs no verifier, resolves every caller the same way, and serves its whole
catalog to all of them, while the posture read places it on the public-subset arm
because the read reports the configured setting rather than an installed
verifier. The read carries no field that separates that deployment from a
verifying one, and the page cannot separate it either. The rule therefore
constrains what the arm licenses the page to state: on the public-subset arm the
page presents the catalog the read returned and states nothing that would be
false on that deployment, asserting neither that artifacts were withheld nor that
hidden artifacts exist. That is the same constraint the empty-versus-filtered
question below already carries. The design pass drives no stub combination of its
own for this deployment, because the read reports it identically to a verifying
registry.

**The sign-in control rule.** The UI carries one authentication control, and it
belongs to the application shell rather than to any surface in the list above.
The rule keys on the posture read's `browser_auth.enabled` and `subject`, both
owned by "The posture read" in `proposals/0013-build-the-13-10-web-ui.md`.

| `browser_auth.enabled` | `subject` | Control rendered |
|:--|:--|:--|
| true | absent | sign-in, as a top-level navigation to the sign-in path the read reports |
| true | present | sign-out, issued as a `POST` from the page carrying the same proof the panel's writes carry, after which the page navigates |
| false | absent or present | neither control |

Sign-out is issued as a `POST` rather than followed as a link because that is the
method the route answers, which "The route methods" in the same proposal owns,
and a control a human clicks has to issue the request the route answers. Both
conjuncts are required on each of the first two rows. The read reports the two
paths only when the flow is enabled, and each route is registered only where the
flow is enabled, so a control rendered on any other combination sends the browser
to a path the registry does not serve, and what comes back is the deployment's
answer for an unregistered path rather than anything the page can present ("The
status an unregistered path receives", in the same proposal). The third row
covers the deployments that run no browser flow, including the gateway-fronted
§13.10 deployment where a subject does resolve because the gateway authenticated
the request; clearing a Podium cookie would not end the gateway's own session
there. A read that does not answer leaves the page holding no value for either
key, so the table decides nothing for that case. It is owned by "The posture
read" in the same proposal, and the identity-states preamble above states the
presentation it fixes.

The control is keyed on the posture read the page takes when it loads. A session
that ends while the page is already rendered is signalled by the catalog read
rather than by the shell, on the terms the expiry-signal rule under "The browser
session" in the same proposal gives it, and the treatment for that transition
carries its own control. What that control may be is bounded by the third row:
where the read reports the browser flow disabled the page renders no
authentication control on any value of `subject`, so the expiry treatment on
such a deployment offers no sign-in affordance and has to state what it offers
in its place.

The transitions matter as much as the states: signing in, signing out, and a
session expiring mid-use while a page is already rendered. The signal for that
last transition is fixed by the expiry-signal rule under "The browser session" in
`proposals/0013-build-the-13-10-web-ui.md`. The catalog read is the panel's
expiry signal. The refusal a write receives when the caller's session can no
longer be verified carries no expiry information and is not an ownership
decision, so a design that reads that refusal as an ended session, or as a
statement about who owns the layer, reaches the wrong state on both counts. The
panel receives one refusal on that path and cannot tell a caller the owner gate
turned away from a caller whose session can no longer be verified, because both
arrive the same way and no field separates them. What the refusal means for
authorization is owned by the layer-write authorization rule, which the layer
panel above states, and it carries no session information.

**Per-surface states.** Each surface needs loading, empty, error, and forbidden.
The following deserve specific attention:

- **Empty versus filtered.** A domain response and a domain listing are
  assembled entirely from the caller's visible set (`LoadDomain` in
  `pkg/registry/core/core.go`, `DomainListing` in
  `pkg/registry/core/domain_listing.go`) and carry no field reporting that
  visibility filtering removed anything, so a domain with no visible artifacts
  looks identical to an anonymous caller and to a user whose visibility excludes
  everything in it. The same filtering produces a second case: when nothing of
  the domain itself is visible the path does not resolve and both reads fail as
  not found, so one URL can render for one caller and read as missing for
  another. Whether the UI distinguishes empty from filtered, and how
  it does so without disclosing that hidden artifacts exist, is a design question
  with a privacy constraint attached.
- **Not-found versus not-permitted.** A single-artifact load for an artifact the
  caller may not see returns the same not-found error as an artifact that does not
  exist, deliberately, so that invisibility discloses nothing
  (`pkg/registry/core/core.go`, which records the denial only in the audit log).
  The batch-load path reports its per-item denial under a distinct code, and
  `docs/reference/error-codes.md` catalogues both codes and records that the
  denial code's response mirrors a not-found result. The UI must not undo the
  concealment by implying the artifact exists.
- **No overlap versus not visible.** The overlap read restricted to an artifact
  the caller cannot see answers the same empty report as a read for an
  artifact that does not exist or overlaps nothing (the similarity section
  above). The viewer's similarity tab and rail section therefore render one
  state for all three, and the similarity page's empty state states only that
  nothing overlaps at the threshold applied. Neither may imply that a hidden
  artifact overlaps the one on screen.
- **No usage versus not visible.** The usage read for an artifact the caller
  cannot see answers the same empty counts as an artifact nobody loaded, synced,
  or found (the usage section above). The usage line, the rail's usage section,
  and the usage page's artifact list therefore render one state for both, and
  none may imply that a hidden artifact exists.
- **Semantic check off.** A registry that does not run the semantic check
  answers the report without semantic peers and without a threshold. The page
  and the viewer then show the word-overlap entries alone, with no threshold
  control, no semantic score, and no statement that a check is missing, because
  the state is the deployment's configuration rather than a failure.

**Errors** arrive as the structured envelope spec §6.10 defines, implemented as
`ErrorResponse` in `pkg/registry/server/server.go` and catalogued for clients in
`docs/reference/error-codes.md`. The design needs a treatment for a
machine-readable code the UI branches on, a prose message, a retry signal that
tells the user whether the condition clears on its own, and an optional
remediation hint that is present for some codes and absent for others. A design
that shows only the message discards the two fields that tell the user what to do.
The code is a stable namespaced identifier drawn from that catalogue, and the
design should assume the message is prose that is not always suitable to show
verbatim.

**Read-only mode.** Spec §13.2.1 defines a degraded mode in which reads continue
to serve and every mutating endpoint is rejected, which
`pkg/registry/server/readonly.go` enforces at a single choke point with one
dedicated error code. §13.2.1 also puts a read-only marker on read responses, so
the UI can present the state before a write is attempted. Every write control on
the layer panel is unavailable at once, so the panel needs a coherent presentation
of that state rather than a failure per button press.

## Out of scope

- Authoring or editing artifacts. The UI is a reader and a layer manager;
  artifacts are authored in git.
- Any admin surface beyond the layer panel.
- Any visual identity beyond what the existing token set already establishes.

## What the design pass should produce

1. Layouts for each surface, including the nested and deep cases rather than only
   a shallow example.
2. The state treatments named above, in particular anonymous browsing, the
   one-time secret reveal, and the destructive-operation confirmation.
3. A component inventory sufficient to build from, given React.
4. A position on the open questions this brief names: how much domain depth to
   render at once, whether to expose relevance score, how to treat sensitivity,
   how to distinguish empty from filtered without disclosing hidden content, and
   whether an unauthenticated caller sees the layer panel given that it has to
   stay available in the standalone deployment.
