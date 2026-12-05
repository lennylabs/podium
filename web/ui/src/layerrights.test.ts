import { describe, expect, it } from 'vitest';

import type { LayerOp, LayerTarget } from './surfaces/layerrights';
import { isFileTransportRepo, mayChangeTrust, mayTake, newLayerTarget, updateTarget } from './surfaces/layerrights';
import { capabilitiesOf } from './session';
import repoTransport from './testdata/repo-transport.json';

// Spec: §13.10 (Layer panel, Trust floor). An update whose patch names no
// path targets the stored class and owner alone, so the local-source rule
// does not withhold the control from the owner of a local layer. The panel's
// Edit and the trust floor page's Update policy read the one target.
describe('updateTarget', () => {
  const ownLocal: LayerTarget = {
    user_defined: true,
    owner: 'alice@acme.com',
    source_type: 'local',
    local_path: '/home/alice/layer',
  };

  it('keeps the class and the owner and moves the source to the stored fields', () => {
    expect(updateTarget(ownLocal)).toEqual({
      user_defined: true,
      owner: 'alice@acme.com',
      stored_source_type: 'local',
      stored_local_path: '/home/alice/layer',
      stored_repo: undefined,
    });
  });

  // Spec: §7.3.1 (Local-source authorization), §13.10 — a trust policy change
  // re-reads the stored source, so it is reserved to an admin on a local layer
  // and on a git layer on the file transport, and open to the owner of a git
  // layer on a network repository or of a git layer with a stray local_path.
  it('reserves a trust policy change of a host-path layer to an admin', () => {
    const closed = { manage_any_layer: false };
    const admin = { manage_any_layer: true };
    const own = { user_defined: true, owner: 'alice@acme.com' };
    const cases: [Record<string, string>, boolean][] = [
      [{ source_type: 'local', local_path: '/home/alice/layer' }, false],
      [{ source_type: 'git', repo: 'file:///srv/repos/alice.git' }, false],
      [{ source_type: 'git', repo: '/srv/repos/alice.git' }, false],
      [{ source_type: 'git', repo: 'https://github.com/alice/layer.git' }, true],
      [{ source_type: 'git', repo: 'git@github.com:alice/layer.git' }, true],
      [{ source_type: 'git', repo: 'https://github.com/alice/layer.git', local_path: '/stray' }, true],
    ];
    for (const [source, want] of cases) {
      const target = updateTarget({ ...own, ...source });
      expect(mayChangeTrust(target, closed, 'alice@acme.com')).toBe(want);
      expect(mayChangeTrust(target, admin, 'alice@acme.com')).toBe(true);
      expect(mayChangeTrust(target, closed, 'bob@acme.com')).toBe(false);
    }
  });

  // Spec: §7.3.1 (Local-source authorization), §13.10 — the client reads the
  // reported repository as the registry reads the stored one. The fixture is
  // written from the registry's classifier by TestRepoTransportFixture, so a
  // string the registry places on the admin arm is withheld here too. The
  // client also withholds where the registry admits, which settles nothing on
  // its own: a reported [redacted], and a one-letter host that a Windows
  // registry reads as a drive.
  it('classifies each repository string as the registry does', () => {
    expect(repoTransport.length).toBeGreaterThan(40);
    for (const row of repoTransport) {
      const got = isFileTransportRepo(row.reported);
      if (row.host_path) {
        expect([row.input, got]).toEqual([row.input, true]);
      } else if (row.reported !== '[redacted]' && !/^[A-Za-z]:/.test(row.reported)) {
        expect([row.input, got]).toEqual([row.input, false]);
      }
    }
  });

  it('withholds where the reported repository settles nothing', () => {
    const table: [string, boolean][] = [
      ['', false],
      ['[redacted]', true],
      ['C:/repos/layer', true],
      ['host:', true],
      ['github.com:', true],
      ['host:\\path', true],
      ['git@host:\\x', true],
      ['my host:path', true],
      ['host\t:path', true],
      ['user@my host:a/b', true],
      ['git@github.com:a/b.git\n', true],
      ['host:22:path', false],
      ['git@github.com:acme/layer.git', false],
    ];
    for (const [repo, want] of table) {
      expect([repo, isFileTransportRepo(repo)]).toEqual([repo, want]);
    }
  });

  it('admits the owner of a local layer and no other non-admin caller', () => {
    const closed = { manage_any_layer: false };
    expect(mayTake('update', updateTarget(ownLocal), closed, 'alice@acme.com')).toBe(true);
    expect(mayTake('update', ownLocal, closed, 'alice@acme.com')).toBe(false);
    expect(mayTake('update', updateTarget(ownLocal), closed, 'bob@acme.com')).toBe(false);
    expect(mayTake('update', updateTarget({ ...ownLocal, user_defined: false }), closed, 'alice@acme.com')).toBe(false);
  });
});

// The client's prediction of the two server gates: the layer-write rule, whose
// Go mirror is TestLayerWriteAuth_UserDefinedOwnerOrAdmin
// (pkg/registry/server/layer_write_auth_test.go), and the local-source rule
// over register, update, restore, and reingest. The table below is keyed on
// what the rule branches on rather than on the control that reads it, so the
// two tables are diffable by eye.
// Spec: §7.3.1, §13.10
describe('mayTake', () => {
  const closed = { manage_any_layer: false };
  const admin = { manage_any_layer: true };
  const ops: LayerOp[] = [
    'register',
    'update',
    'restore',
    'reingest',
    'unregister',
    'reorder',
  ];

  /** ownGit is a user-defined layer alice owns whose source reads no host
   * path. Every operation is admitted on it for her. */
  const ownGit: LayerTarget = {
    user_defined: true,
    owner: 'alice@acme.com',
    source_type: 'git',
  };
  /** fileTransportRow is a stored record whose repository string resolves to
   * go-git's file transport. LayerRecord satisfies LayerTarget structurally
   * and carries the reported repo, which the client classifies. */
  const fileTransportRow = {
    user_defined: true,
    owner: 'alice@acme.com',
    source_type: 'git',
    repo: '/srv/other-tenant',
  };
  /** ownLocal is the same layer registered against a directory on the
   * registry host, which is what the local-source rule guards. */
  const ownLocal: LayerTarget = {
    user_defined: true,
    owner: 'alice@acme.com',
    source_type: 'local',
    local_path: '/Users/alice/registry',
  };

  it('mirrors the server arms over the caller, the target, and the operation', () => {
    const cases: {
      name: string;
      target: LayerTarget;
      caps: { manage_any_layer: boolean };
      subject: string;
      want: LayerOp[];
    }[] = [
      // The layer-write rule's four callers over a target that names no host
      // path: the stored owner and a tenant admin are authorized, and a
      // different verified subject and a caller resolving no subject are not.
      { name: 'owner', target: ownGit, caps: closed, subject: 'alice@acme.com', want: ops },
      { name: 'other-subject', target: ownGit, caps: closed, subject: 'bob@acme.com', want: [] },
      { name: 'no-subject', target: ownGit, caps: closed, subject: '', want: [] },
      { name: 'admin', target: ownGit, caps: admin, subject: 'bob@acme.com', want: ops },
      // An admin-defined layer carries no owner any caller matches, whatever
      // its stored Owner field says.
      {
        name: 'admin-defined row, its stored owner',
        target: { user_defined: false, owner: 'alice@acme.com', source_type: 'git' },
        caps: closed,
        subject: 'alice@acme.com',
        want: [],
      },
      // A record carrying neither key is admin-defined and unowned.
      { name: 'bare record', target: { source_type: 'git' }, caps: closed, subject: 'alice@acme.com', want: [] },
      // The local-source rule: the four operations that read the source are
      // refused on a host path, and unregister and reorder name no path and
      // re-read none, so they stay with the write rule alone.
      {
        name: 'owner of a local layer',
        target: ownLocal,
        caps: closed,
        subject: 'alice@acme.com',
        want: ['unregister', 'reorder'],
      },
      { name: 'admin on a local layer', target: ownLocal, caps: admin, subject: 'bob@acme.com', want: ops },
      // The update target carries the record's class and owner with the
      // patch's fields for the rest. A patch that names no path is admitted
      // on the same row the reingest above is refused on, which is what keeps
      // Edit present while the Local path field inside it is withheld.
      {
        name: 'owner patching a local layer without its path',
        target: { user_defined: true, owner: 'alice@acme.com' },
        caps: closed,
        subject: 'alice@acme.com',
        want: ops,
      },
      {
        name: 'owner patching a local layer with its path',
        target: { user_defined: true, owner: 'alice@acme.com', local_path: '/Users/alice/registry' },
        caps: closed,
        subject: 'alice@acme.com',
        want: ['unregister', 'reorder'],
      },
      // Spec: §13.10 (Layer panel) — a git layer is classified on its
      // repository string, so a repository that resolves to the file
      // transport, or that the layer object reports as [redacted], is on the
      // admin arm for every operation that reads the source, Reingest and
      // Restore included, and a network repository is not.
      {
        name: 'owner of a git layer whose repository is a host path',
        target: fileTransportRow,
        caps: closed,
        subject: 'alice@acme.com',
        want: ['unregister', 'reorder'],
      },
      {
        name: 'owner of a git layer whose repository is a file URL',
        target: { ...fileTransportRow, repo: 'file:///srv/repos/alice.git' },
        caps: closed,
        subject: 'alice@acme.com',
        want: ['unregister', 'reorder'],
      },
      {
        name: 'owner of a git layer whose repository is reported redacted',
        target: { ...fileTransportRow, repo: '[redacted]' },
        caps: closed,
        subject: 'alice@acme.com',
        want: ['unregister', 'reorder'],
      },
      {
        name: 'owner of a git layer on a network repository',
        target: { ...fileTransportRow, repo: 'git@github.com:alice/layer.git' },
        caps: closed,
        subject: 'alice@acme.com',
        want: ops,
      },
      { name: 'admin on a git layer whose repository is a host path', target: fileTransportRow, caps: admin, subject: 'bob@acme.com', want: ops },
      // A git layer carrying a stored path is admitted: the Git transport
      // never reads that path, and the server admits the same layer.
      {
        name: 'owner of a git layer carrying a stored path',
        target: {
          user_defined: true,
          owner: 'alice@acme.com',
          source_type: 'git',
          local_path: '/tmp/stale',
        },
        caps: closed,
        subject: 'alice@acme.com',
        want: ops,
      },
      // A custom source type carrying a path is classified on the path, the
      // way the server classifies it.
      {
        name: 'owner of a custom-source layer carrying a path',
        target: {
          user_defined: true,
          owner: 'alice@acme.com',
          source_type: 'oci',
          local_path: '/tmp/oci',
        },
        caps: closed,
        subject: 'alice@acme.com',
        want: ['unregister', 'reorder'],
      },
      // The registration the dialog would build under an unused ID. A caller
      // who resolves a subject owns it; a caller who resolves none falls
      // through to the admin arm, which is the arm the register handler
      // decides.
      { name: 'registration by alice', target: newLayerTarget('alice@acme.com'), caps: closed, subject: 'alice@acme.com', want: ops },
      { name: 'registration by no caller', target: newLayerTarget(''), caps: closed, subject: '', want: [] },
      { name: 'registration on a registry authenticating none', target: newLayerTarget(''), caps: admin, subject: '', want: ops },
      // The registration the dialog's class control would build. It carries
      // no owner the caller matches, so it reduces to the admin arm.
      {
        name: 'admin-defined registration by an authenticated non-admin',
        target: { user_defined: false, owner: 'alice@acme.com' },
        caps: closed,
        subject: 'alice@acme.com',
        want: [],
      },
      // The registration the dialog's Local folder option would build.
      {
        name: 'local registration by an authenticated non-admin',
        target: { user_defined: true, owner: 'alice@acme.com', source_type: 'local' },
        caps: closed,
        subject: 'alice@acme.com',
        want: ['unregister', 'reorder'],
      },
    ];
    for (const c of cases) {
      const got = ops.filter((op) => mayTake(op, c.target, c.caps, c.subject));
      expect(got, c.name).toEqual(c.want);
    }
  });

  // The reorder request names the moved row's own class block and the handler
  // refuses the whole call on the first row it cannot write, so the block is
  // settled with every. It carries no condition on the block's length.
  it('settles a reorder over every row of the block the move would name', () => {
    const mine: LayerTarget[] = [
      { user_defined: true, owner: 'alice@acme.com' },
      { user_defined: true, owner: 'alice@acme.com', source_type: 'local', local_path: '/tmp/x' },
    ];
    const mixed: LayerTarget[] = [...mine, { user_defined: false, owner: 'ops@acme.com' }];
    const settle = (block: LayerTarget[]): boolean =>
      block.every((row) => mayTake('reorder', row, closed, 'alice@acme.com'));
    expect(settle(mine)).toBe(true);
    expect(settle(mixed)).toBe(false);
    expect(settle([mine[0]])).toBe(true);
  });
});

// The closed default. A read that did not answer and an answered read that
// carried no object both report every member false, so no call site has to
// remember it.
// Spec: §7.3.4
describe('capabilitiesOf', () => {
  it('reports every member false where the read answered nothing', () => {
    expect(capabilitiesOf(null)).toEqual({ manage_any_layer: false });
    expect(
      capabilitiesOf({
        identity_provider_configured: true,
        public_mode: false,
        browser_auth: { enabled: false },
      }),
    ).toEqual({ manage_any_layer: false });
  });

  it('reports what the read carried', () => {
    expect(
      capabilitiesOf({
        identity_provider_configured: false,
        public_mode: false,
        browser_auth: { enabled: false },
        layer_capabilities: { manage_any_layer: true },
      }),
    ).toEqual({ manage_any_layer: true });
  });
});

// Spec: §7.3.1 (Layer IDs). A stored layer whose ID breaks the layer ID rule
// takes no write but its unregister, for every caller, so every surface that
// reads these predicates withholds the other controls.
describe('a layer whose ID breaks the rule', () => {
  const admin = { manage_any_layer: true } as Parameters<typeof mayTake>[2];
  const target = { invalid_id: true, source_type: 'git' };
  it('takes only an unregister', () => {
    for (const op of ['update', 'restore', 'reingest', 'reorder', 'register'] as const) {
      expect(mayTake(op, target, admin, 'erin')).toBe(false);
    }
    expect(mayTake('unregister', target, admin, 'erin')).toBe(true);
    expect(mayChangeTrust(updateTarget(target), admin, 'erin')).toBe(false);
    expect(mayChangeTrust(updateTarget({ source_type: 'git' }), admin, 'erin')).toBe(true);
  });
});
