// The §6.10 registry error surface. It lives in its own module so the
// delivery check (delivery.ts) and the client (index.ts) both raise it without
// importing each other; index.ts re-exports every name.

export class RegistryError extends Error {
  constructor(
    public readonly code: string,
    message: string,
    public readonly retryable: boolean = false,
    // spec: §6.10 — the full envelope carries a machine-readable details map
    // (for example {runtime_iss: ...}) and an operator remediation hint.
    // Callers read both off the error; they default to an empty map
    // and empty string when the registry omits them.
    public readonly details: Record<string, unknown> = {},
    public readonly suggestedAction: string = "",
  ) {
    super(`${code}: ${message}`);
    this.name = "RegistryError";
  }
}

// RegistryReadOnly is thrown when a write is rejected because the
// registry is in §13.2.1 read-only mode (the §6.10 registry.read_only
// error code). It extends RegistryError, so callers that catch the base
// error keep working while callers that want to retry once the registry
// leaves read-only mode can catch this type specifically.
export class RegistryReadOnly extends RegistryError {
  constructor(
    message: string,
    retryable = false,
    details: Record<string, unknown> = {},
    suggestedAction = "",
  ) {
    super("registry.read_only", message, retryable, details, suggestedAction);
    this.name = "RegistryReadOnly";
  }
}

// The §6.10 code of a §7.2.3 client version floor refusal.
export const CODE_CLIENT_VERSION_UNSUPPORTED = "registry.client_version_unsupported";

// spec: §7.2.3 — the number of code points a client keeps of a rendered
// refusal message.
const MAX_RENDERED_CODE_POINTS = 1024;

// renderFloorMessage prepares a §7.2.3 refusal message for display: a lone
// surrogate (what invalid UTF-8 becomes once decoded) is replaced with
// U+FFFD, every control character (Unicode general category Cc) is removed,
// and the first 1024 code points are kept, so the message cannot carry a
// terminal escape sequence. An empty result is replaced by the code.
//
// Spec: §7.2.3
export function renderFloorMessage(message: unknown): string {
  const text = typeof message === "string" ? message.toWellFormed() : "";
  const kept = Array.from(text.replace(/\p{Cc}/gu, "")).slice(0, MAX_RENDERED_CODE_POINTS).join("");
  return kept || CODE_CLIENT_VERSION_UNSUPPORTED;
}

// ClientVersionUnsupported is thrown when the registry refuses this SDK
// release as older than its minimum version (§7.2.3). It extends
// RegistryError, so callers that catch the base error keep working. Its
// message is the rendered refusal message alone, so a program that prints
// the error shows the upgrade notice, and details carries client, version,
// and minimum.
export class ClientVersionUnsupported extends RegistryError {
  constructor(
    message: string,
    retryable = false,
    details: Record<string, unknown> = {},
    suggestedAction = "",
  ) {
    super(CODE_CLIENT_VERSION_UNSUPPORTED, message, retryable, details, suggestedAction);
    this.name = "ClientVersionUnsupported";
    this.message = message;
  }
}

// The §6.10 code of a served record whose version is above the highest
// version this release implements (§4.7.10), that version, and the highest
// version a consumer reports as one it does not implement.
export const CODE_RECORD_VERSION_UNSUPPORTED = "materialize.record_version_unsupported";
export const RECORD_VERSION_IMPLEMENTED = 3;
export const RECORD_VERSION_MAX = 2147483647;

// RecordVersionUnsupported is thrown when the registry serves a delivery
// record of a version this SDK release does not implement (§4.7.10 step 2).
// It extends RegistryError, so callers that catch the base error keep
// working. Its message is the upgrade notice alone, details carries served
// and implemented, and it is not retryable.
//
// Spec: §4.7.10 (Verification procedure step 2), §6.10, §7.6
export class RecordVersionUnsupported extends RegistryError {
  readonly served: number;

  constructor(served: number) {
    const message =
      `The registry served delivery record version ${served}, which this release of the ` +
      "Podium client does not implement; update the client.";
    super(
      CODE_RECORD_VERSION_UNSUPPORTED,
      message,
      false,
      { served, implemented: RECORD_VERSION_IMPLEMENTED },
      `Update the client to a release that implements delivery record version ${served}.`,
    );
    this.name = "RecordVersionUnsupported";
    this.message = message;
    this.served = served;
  }
}

// registryErrorFromEnvelope builds the §6.10 error for a structured
// envelope, choosing the most specific subclass for the code.
// registry.read_only (§13.2.1) maps to RegistryReadOnly,
// registry.client_version_unsupported (§7.2.3) to ClientVersionUnsupported,
// and every other code maps to the base RegistryError.
export function registryErrorFromEnvelope(env: {
  code?: unknown;
  message?: unknown;
  retryable?: unknown;
  details?: unknown;
  suggested_action?: unknown;
}): RegistryError {
  const code = (env.code as string) ?? "registry.unknown";
  const message = (env.message as string) ?? "";
  const retryable = Boolean(env.retryable);
  // spec: §6.10 — preserve the machine-readable details map and the operator
  // remediation hint so callers can read the full envelope.
  const details =
    env.details && typeof env.details === "object"
      ? (env.details as Record<string, unknown>)
      : {};
  const suggestedAction =
    typeof env.suggested_action === "string" ? env.suggested_action : "";
  if (code === CODE_CLIENT_VERSION_UNSUPPORTED) {
    return new ClientVersionUnsupported(
      renderFloorMessage(message),
      retryable,
      details,
      suggestedAction ? renderFloorMessage(suggestedAction) : "",
    );
  }
  if (code === "registry.read_only") {
    return new RegistryReadOnly(message, retryable, details, suggestedAction);
  }
  return new RegistryError(code, message, retryable, details, suggestedAction);
}

// MAX_ERROR_BODY is how much of an error body the SDK reads, as the Go
// consumer reads at most 64 KiB of a refusal.
const MAX_ERROR_BODY = 64 * 1024;

// readCapped reads at most max bytes of the response body. It returns
// undefined, and cancels the stream, for a longer body, so a body that never
// ends cannot hold the call.
async function readCapped(resp: Response, max: number): Promise<Uint8Array | undefined> {
  if (!resp.body) return new Uint8Array();
  const reader = resp.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    total += value.length;
    if (total > max) {
      await reader.cancel();
      return undefined;
    }
    chunks.push(value);
  }
  const out = new Uint8Array(total);
  let at = 0;
  for (const c of chunks) {
    out.set(c, at);
    at += c.length;
  }
  return out;
}

// errorFromResponse builds the §6.10 error of a non-OK registry response
// from its envelope, reading at most 64 KiB of its body, so a refusal of any request surfaces as its most
// specific error, ClientVersionUnsupported included (§7.2.3). A body that is
// no envelope yields fallbackCode with fallbackMessage.
//
// Spec: §6.10, §7.2.3
export async function errorFromResponse(
  resp: Response,
  fallbackCode: string,
  fallbackMessage: string,
): Promise<RegistryError> {
  let envelope: Record<string, unknown> = {};
  try {
    const body = await readCapped(resp, MAX_ERROR_BODY);
    const parsed: unknown = body === undefined ? undefined : JSON.parse(new TextDecoder().decode(body));
    if (parsed && typeof parsed === "object") envelope = parsed as Record<string, unknown>;
  } catch {
    // A body that is not JSON keeps the fallback.
  }
  if (typeof envelope.code !== "string" || envelope.code === "") {
    return new RegistryError(fallbackCode, fallbackMessage);
  }
  return registryErrorFromEnvelope({
    code: envelope.code,
    message: envelope.message ?? fallbackMessage,
    retryable: envelope.retryable,
    details: envelope.details,
    suggested_action: envelope.suggested_action,
  });
}
