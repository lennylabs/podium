// The domain browser: the entry point and the primary navigation over the
// §4.2 domain hierarchy. It renders the caller's position in that hierarchy
// at every level, and it states nothing about what a response does not carry.

import { useState } from 'react';

import { SubdomainTiles } from './DomainAtScale';
import { DomainTable } from './DomainTable';
import { Breadcrumb } from '../components/Breadcrumb';
import { Prose } from '../components/Prose';
import { Badge, ErrorPage, Loading } from '../components/primitives';
import { loadDomain } from '../api';
import { domainTitle } from '../route';
import { useAsync, useErrorReport } from '../useAsync';

// The browser lists the immediate children and follows a link for the rest,
// and it reads the second returned level for the child's own subdomain count
// rather than drawing it. The request stays two levels deep and the page
// stays one.
const renderedDepth = 2;

/** DomainBrowser is one domain page: the header, the description and the
 * keywords `load_domain` returns, the subdomains it lists as tiles, and below
 * them the one table of the domain's artifacts, which reads the §7.3.6 domain
 * listing. The page lists artifacts nowhere else, so the capped notable list
 * `load_domain` returns is not drawn (§13.10).
 *
 * `subtree` is the address's "Including subdomains" choice. */
export function DomainBrowser({
  path,
  subtree = false,
  onError,
}: {
  path: string;
  subtree?: boolean;
  onError: (err: unknown) => void;
}) {
  const domain = useAsync(() => loadDomain(path, renderedDepth), [path]);
  const [counts, setCounts] = useState<{ path: string; direct: number; subtree: number } | null>(null);
  useErrorReport(domain.error, onError);

  if (domain.loading) {
    return <Loading label="Loading the domain." />;
  }
  if (domain.error !== null) {
    // The browser has no header, no listing, and no breadcrumb left standing
    // around a banner, so a failed read is the whole surface.
    return (
      <ErrorPage
        error={domain.error}
        title="No such domain"
        subject={path === '' ? undefined : path}
        onRetry={domain.reload}
        testID="domain-failed"
      />
    );
  }
  const body = domain.value;
  if (body === null) {
    return null;
  }
  const root = body.path === '';
  // The artifact badge states the listing's two counts, the figures the
  // table's switch states, so the header and the table agree on what the
  // domain holds. Until the listing answers, and where it fails, the header
  // draws no artifact badge.
  const held = counts !== null && counts.path === body.path ? counts : null;

  return (
    <section className="surface" aria-label="Domain browser">
      <Breadcrumb path={body.path} />
      <div className="domain-head">
        <h1>{domainTitle(body.path)}</h1>
        <div className="domain-counts">
          {held !== null && <HeldBadge direct={held.direct} subtree={held.subtree} />}
          {/* Nothing is a subdomain of the root, so the entry screen counts
              the top-level domains by that name. */}
          <CountBadge count={body.subdomains.length} noun={root ? 'domain' : 'subdomain'} />
        </div>
      </div>
      {/* A domain with no description of its own is told it carries none. The
          root is told what it is instead: §4.5.5 fixes that the root has no
          description to carry, so reporting the absence states a defect where
          there is none. */}
      {/* §4.5.5 returns the requested domain's own long-form body here, which
          is the markdown below the DOMAIN.md frontmatter. It goes through the
          same sanitized rendering path the artifact body takes. */}
      {body.description !== undefined && body.description !== '' ? (
        <Prose body={body.description} className="prose lead" testID="domain-description" />
      ) : root ? (
        <p className="quiet lead">This is the top of the domain hierarchy, and every domain the registry holds sits below it.</p>
      ) : (
        <p className="quiet lead">This domain carries no description.</p>
      )}
      {body.keywords !== undefined && body.keywords.length > 0 && (
        <ul className="tag-list">
          {body.keywords.map((keyword) => (
            <li key={keyword} className="keyword">
              {keyword}
            </li>
          ))}
        </ul>
      )}

      {/* The subdomains are tiles on every domain page. A leaf is an ordinary
          position in the §4.2 hierarchy, so its absence is one quiet line
          rather than a card. */}
      {body.subdomains.length > 0 ? (
        <SubdomainTiles subdomains={body.subdomains} parent={body.path} />
      ) : (
        <p className="quiet subdomains-absent">
          {root ? 'The registry holds no domains.' : 'No subdomains are nested under this one.'}
        </p>
      )}

      {/* The table is keyed on the path, so a move to another domain starts
          its order, filter, and pages over. */}
      <DomainTable
        key={body.path}
        path={body.path}
        subtree={subtree}
        onCounts={(direct, sub) => {
          setCounts({ path: body.path, direct, subtree: sub });
        }}
      />
    </section>
  );
}

/** CountBadge states one of the two figures the domain response reports, as a
 * marker beside the domain name rather than as a sentence under it. The count
 * is set in caps for the same reason a type is (`components/primitives.tsx`,
 * `TypeBadge`), in the text rather than in the stylesheet.
 *
 * A zero draws nothing. The listing below the header already states an empty
 * one in prose, so a "0 ARTIFACTS" marker beside the title repeats it in the
 * position the page reserves for what the domain holds. */
function CountBadge({ count, noun }: { count: number; noun: string }) {
  if (count === 0) {
    return null;
  }
  const label = count === 1 ? noun : `${noun}s`;
  return <Badge tone="soft">{`${String(count)} ${label}`.toUpperCase()}</Badge>;
}

/** HeldBadge states what the domain holds, from the listing's two counts: the
 * direct set "here" and the subtree set "in all", as the design draws them, or
 * one figure where the two sets are equal. A domain that holds nothing draws
 * no badge, for the reason CountBadge draws none for a zero. */
function HeldBadge({ direct, subtree }: { direct: number; subtree: number }) {
  if (subtree === 0) {
    return null;
  }
  if (direct === subtree) {
    return <CountBadge count={subtree} noun="artifact" />;
  }
  return <Badge tone="soft">{`${String(direct)} here · ${String(subtree)} in all`.toUpperCase()}</Badge>;
}
