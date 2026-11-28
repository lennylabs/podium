// The public key of a §4.7.11 key-based signer: one PEM block of type
// PUBLIC KEY holding the DER SubjectPublicKeyInfo of an ECDSA P-256 key with
// its point in uncompressed form. Mirrors sign.ParseAttestationPublicKey.

import { fileDigest } from "./record.js";

export interface AttestationPublicKey {
  // der is the SubjectPublicKeyInfo the block holds.
  der: Uint8Array;
  // id is sha256: and the lowercase hex digest of der, the identifier of the
  // signer that a lock file and a warning name.
  id: string;
}

function count(s: string, sub: string): number {
  return s.split(sub).length - 1;
}

// trimLine removes a line's carriage return and trailing spaces and tabs, as
// Go's encoding/pem reads a line.
function trimLine(line: string): string {
  return line.replace(/\r$/, "").replace(/[ \t]+$/, "");
}

// pemBody reads the one PEM block of trimmed text by the rules of Go's
// pem.Decode: the BEGIN line opens the text and may carry trailing spaces
// and tabs, a body line that holds a colon is a header, spaces, tabs, and
// line breaks inside the base64 are skipped, the base64 is padded standard
// base64, and the END line names the same type and ends the text.
function pemBody(trimmed: string): { type: string; der: Uint8Array } {
  const nl = trimmed.indexOf("\n");
  if (nl < 0) throw new Error("the PEM block does not decode");
  const typeLine = trimLine(trimmed.slice(0, nl));
  if (!typeLine.startsWith("-----BEGIN ") || !typeLine.endsWith("-----") || typeLine.length < 16) {
    throw new Error("the PEM block does not decode");
  }
  const type = typeLine.slice("-----BEGIN ".length, -"-----".length);
  const endAt = trimmed.indexOf("\n-----END ", nl - 1);
  if (endAt < 0) throw new Error("the PEM block does not decode");
  const endLine = trimLine(trimmed.slice(endAt + 1));
  if (endLine !== `-----END ${type}-----`) throw new Error("the value holds text after the PEM block, or the block does not end");
  const body = endAt > nl ? trimmed.slice(nl + 1, endAt) : "";
  const lines = body.split("\n");
  if (lines.some((l) => l.includes(":"))) throw new Error("the PEM block holds a header line");
  const b64 = body.replace(/[ \t\r\n]/g, "");
  if (!/^[A-Za-z0-9+/]*={0,2}$/.test(b64) || b64.length % 4 !== 0) throw new Error("the PEM block does not decode");
  return { type, der: Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)) };
}

// parsePublicKey reads a public_key value: one PEM block of type PUBLIC KEY,
// with only white space around it, that holds the DER encoding Go's
// x509.MarshalPKIXPublicKey writes for an ECDSA P-256 key. A second block,
// text beside the block, a header line, a block that does not decode, and a
// key of another algorithm or curve are refused.
//
// Spec: §4.7.11 (Key-based signers)
export async function parsePublicKey(text: string): Promise<AttestationPublicKey> {
  const trimmed = text.replace(/^[ \t\r\n]+|[ \t\r\n]+$/g, "");
  if (!trimmed.startsWith("-----BEGIN ")) throw new Error("the value does not open with a PEM block");
  if (count(trimmed, "-----BEGIN") !== 1 || count(trimmed, "-----END") !== 1) {
    throw new Error("the value holds text or a second block beside the PEM block");
  }
  const { type, der } = pemBody(trimmed);
  if (type !== "PUBLIC KEY") throw new Error(`the PEM block has the type ${JSON.stringify(type)}, not PUBLIC KEY`);
  const { createPublicKey } = await import("node:crypto");
  let key;
  try {
    key = createPublicKey({ key: Buffer.from(der), format: "der", type: "spki" });
  } catch {
    throw new Error("the PEM block holds no SubjectPublicKeyInfo that decodes");
  }
  if (key.asymmetricKeyType !== "ec") {
    throw new Error(`the key is a ${String(key.asymmetricKeyType)} key; a key-based signer takes an ECDSA P-256 key`);
  }
  if (key.asymmetricKeyDetails?.namedCurve !== "prime256v1") {
    throw new Error(`the key is on the ${String(key.asymmetricKeyDetails?.namedCurve)} curve; a key-based signer takes an ECDSA P-256 key`);
  }
  const canonical = new Uint8Array(key.export({ type: "spki", format: "der" }));
  if (canonical.length !== der.length || canonical.some((b, i) => b !== der[i])) {
    throw new Error("the PEM block does not hold the DER encoding of the key with an uncompressed point");
  }
  return { der, id: await fileDigest(der) };
}
