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

const BEGIN = "-----BEGIN PUBLIC KEY-----";
const END = "-----END PUBLIC KEY-----";

function count(s: string, sub: string): number {
  return s.split(sub).length - 1;
}

// decodePemBody decodes the base64 lines of a PEM block. Each line holds
// base64 characters alone, so a header line is refused.
function decodePemBody(lines: string[]): Uint8Array {
  const text = lines.map((l) => l.trim()).join("");
  if (!/^[A-Za-z0-9+/]*={0,2}$/.test(text) || text.length % 4 !== 0 || text.length === 0) {
    throw new Error("the PEM block does not decode");
  }
  return Uint8Array.from(atob(text), (c) => c.charCodeAt(0));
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
  const lines = trimmed.split(/\r?\n/);
  if (lines[0] !== BEGIN) throw new Error("the PEM block is not of type PUBLIC KEY");
  if (lines[lines.length - 1] !== END) throw new Error("the value holds text after the PEM block, or the block does not end");
  const der = decodePemBody(lines.slice(1, -1));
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
