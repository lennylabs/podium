// What the caller may take on a layer. One predicate, because the server
// composes one: authorizeLayerWrite's two arms
// (pkg/registry/server/layers.go) and authorizeLocalSource's admin arm, which
// applies to register, update, restore, and reingest and to neither
// unregister nor reorder. The admin arm reads the target's source type, its
// filesystem path, and its repository, whose string isFileTransportRepo
// classifies as the registry's go-git endpoint parser does; the fixture
// web/ui/src/testdata/repo-transport.json, which a Go test writes from the
// registry's classifier, keeps the two from drifting. Its Go mirror is
// TestLayerWriteAuth_UserDefinedOwnerOrAdmin
// (pkg/registry/server/layer_write_auth_test.go), and the two tables are
// meant to be diffable by eye.
//
// Spec: §7.3.1, §13.10

import type { LayerCapabilities } from "../session";

/** LayerOp is the §7.3.1 write operation a control would take. */
export type LayerOp =
  | "register"
  | "update"
  | "restore"
  | "reingest"
  | "unregister"
  | "reorder";

/** LayerTarget is the layer as the operation would name it: the stored record
 * for unregister, restore, reingest, and reorder; for update the stored
 * record's user_defined and owner with source_type omitted and local_path
 * taken from the patch, and the stored source in the stored_ fields; and for
 * register the registration the dialog would build, carrying the class it
 * asks for and the registrant as owner. LayerRecord satisfies it
 * structurally, so a caller passes a row directly. */
export interface LayerTarget {
  user_defined?: boolean;
  owner?: string;
  source_type?: string;
  local_path?: string;
  /** repo is the target's repository in the form the layer object reports
   * it; a stored row carries it, and a register or update target carries
   * none. */
  repo?: string;
  /** stored_source_type, stored_local_path, and stored_repo are the source
   * of the stored layer an update names. The patch fields above decide the
   * update; these decide a trust policy change, which re-reads the stored
   * source through the ingest cycle it requests (§7.3.1 Local-source
   * authorization). */
  stored_source_type?: string;
  stored_local_path?: string;
  stored_repo?: string;
  /** invalid_id marks a stored layer whose ID breaks the §4.6 layer ID rule.
   * The registry refuses every write on it but its unregister (§7.3.1 Layer
   * IDs). */
  invalid_id?: boolean;
}

/** ownedByCaller is the panel's ownership marker. It is a property of a
 * user-defined row alone: on such a row it compares the row's stored owner
 * against the caller's own subject, and the posture read reports a subject
 * only where one resolves, so a caller with no subject carries no marker on
 * any row. An admin-defined row carries no marker on any value of its stored
 * owner, because the write rule authorizes a tenant admin alone there and
 * that owner names no authorized subject. */
export function ownedByCaller(target: LayerTarget, subject: string): boolean {
  return (
    target.user_defined === true && subject !== "" && target.owner === subject
  );
}

/** namesHostPath reports whether the operation's target names a filesystem
 * path on the registry host. It is the server predicate, with its git
 * carve-out: a stored git layer carrying a local_path is admitted by the
 * server, because the Git transport never reads that path, and a client
 * predicate without the term would hide Reingest and Restore from the
 * non-admin owner who holds them. A repository string that resolves to the
 * Git file transport names such a path, so a stored git layer on one is on
 * the admin arm (§13.10 Layer panel). */
export function namesHostPath(target: LayerTarget): boolean {
  return (
    target.source_type === "local" ||
    (target.source_type !== "git" && (target.local_path ?? "") !== "") ||
    isFileTransportRepo(target.repo ?? "")
  );
}

/** newLayerTarget is the registration the dialog would build under an unused
 * ID: user-defined, owned by the registrant, naming no filesystem path. Every
 * reader of the register prediction shares it, so the control that takes the
 * operation and the copy that instructs a reader to press it read one value
 * rather than two statements of the same reduction. On this target mayTake is
 * caps.manage_any_layer || ownedByCaller(target, subject), and ownedByCaller's
 * own empty-subject guard is what makes a caller who resolves none fall
 * through to the admin arm, which is the arm the register handler decides.
 * The dialog's own layer-class control and its Local folder option predict a
 * different registration and build their own target. */
export function newLayerTarget(subject: string): LayerTarget {
  return { user_defined: true, owner: subject };
}

/** updateTarget is the target of an update whose patch names no filesystem
 * path: the stored layer's class and owner, with the patch's source type
 * omitted, and the stored source type, path, and repository, which settle a
 * trust policy change (mayChangeTrust). The layer panel's Edit control and the
 * trust floor page's Update policy control open the same dialog on the same
 * target, so both read it from here. The dialog's Local path field patches a
 * path and builds its own target. */
export function updateTarget(layer: LayerTarget & { repo?: string }): LayerTarget {
  return {
    user_defined: layer.user_defined,
    owner: layer.owner,
    invalid_id: layer.invalid_id,
    stored_source_type: layer.source_type,
    stored_local_path: layer.local_path,
    stored_repo: layer.repo,
  };
}

/** mayChangeTrust reports whether the registry would admit this caller on an
 * update that changes the trust policy of the layer target names, a target
 * updateTarget built. Such an update requests an ingest cycle that re-reads
 * the stored source, so a stored source that names a filesystem path on the
 * registry host, a local layer or a git repository on the file transport,
 * puts it on the local-source rule's admin arm, as a reingest of that layer
 * is. The dialog's Trust section and the trust floor page's Update policy
 * control read it. It is false for a layer whose ID breaks the §4.6 layer ID
 * rule, through mayTake, because the registry refuses every update of one.
 *
 * Spec: §7.3.1 (Local-source authorization), §13.10 (Layer panel) */
export function mayChangeTrust(
  target: LayerTarget,
  caps: LayerCapabilities,
  subject: string,
): boolean {
  const storedHostPath = namesHostPath({
    source_type: target.stored_source_type,
    local_path: target.stored_local_path,
    repo: target.stored_repo,
  });
  return mayTake("update", target, caps, subject) && (caps.manage_any_layer || !storedHostPath);
}

/** isFileTransportRepo reports whether a repository string, in the form the
 * layer object reports it, names a filesystem path on the registry host, as
 * the registry classifies the stored string through go-git's endpoint parser
 * (isFileTransportRepo in pkg/registry/server/layer_capabilities.go):
 *
 * - An empty string names nothing.
 * - [redacted], the reported form of a string whose URL does not parse,
 *   settles nothing; the registry treats a string it cannot parse as a host
 *   path, so the client does too.
 * - A string with a scheme, any text without a ":" followed by "://", names
 *   the file transport when the scheme is file in either case, and names a
 *   host path as well when the text is no valid URL scheme, which go-git
 *   cannot parse.
 * - Otherwise an scp-like string, go-git's pattern below with no "/" before
 *   the first ":", names a network endpoint, and any other string is a local
 *   path. A one-letter host, which go-git reads as a Windows drive on a
 *   Windows registry, is read as a local path, which withholds the control.
 *
 * Spec: §7.3.1 (Local-source authorization), §13.10 (Layer panel) */
export function isFileTransportRepo(repo: string): boolean {
  if (repo === "") {
    return false;
  }
  if (repo === "[redacted]") {
    return true;
  }
  if (/^[^:]+:\/\//.test(repo)) {
    const scheme = /^([A-Za-z][A-Za-z0-9+.-]*):\/\//.exec(repo);
    return scheme === null || scheme[1].toLowerCase() === "file";
  }
  return !scpLike(repo);
}

/** scpLikePattern is go-git's scp-like pattern,
 * ^(?:([^@]+)@)?([^:\s]+):(?:([0-9]{1,5}):)?([^\\].*)$, with RE2's \s spelled
 * as its ASCII set and RE2's . spelled as every character but a line feed. */
const scpLikePattern = /^(?:([^@]+)@)?([^:\t\n\f\r ]+):(?:([0-9]{1,5}):)?([^\\][^\n]*)$/;

/** scpLike reports whether go-git reads repo as an scp-like ssh endpoint: it
 * matches the pattern, no "/" precedes its first ":", and it is not a
 * one-letter drive prefix. */
function scpLike(repo: string): boolean {
  if (!scpLikePattern.test(repo)) {
    return false;
  }
  const beforeColon = repo.slice(0, repo.indexOf(":"));
  if (beforeColon.includes("/")) {
    return false;
  }
  return !/^[A-Za-z]:/.test(repo);
}

/** mayTake reports whether the registry would admit this caller on this
 * operation against this target. Presence of every control that would take a
 * §7.3.1 layer write is decided by it and by nothing else; the present
 * controls are then disabled by the §13.2.1 read-only marker, and a refusal
 * the target's own fields do not settle is drawn on the row it came back on.
 *
 * Spec: §7.3.1 */
export function mayTake(
  op: LayerOp,
  target: LayerTarget,
  caps: LayerCapabilities,
  subject: string,
): boolean {
  // Spec: §7.3.1 (Layer IDs). A stored layer whose ID breaks the layer ID
  // rule takes no write but its unregister, whoever the caller is.
  if (target.invalid_id === true && op !== "unregister") {
    return false;
  }
  const authorized = caps.manage_any_layer || ownedByCaller(target, subject);
  return (
    authorized &&
    (!reads(op) || !namesHostPath(target) || caps.manage_any_layer)
  );
}

/** reads is the local-source rule's call-site table: the operations that read
 * the layer's source, which are the ones the rule guards. unregister and
 * reorder name no path and re-read none, so neither reaches the path term. */
function reads(op: LayerOp): boolean {
  return (
    op === "register" || op === "update" || op === "restore" || op === "reingest"
  );
}
