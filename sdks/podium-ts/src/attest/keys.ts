// The public key of a §4.7.11 key-based signer: one PEM block of type
// PUBLIC KEY holding the DER SubjectPublicKeyInfo of an ECDSA P-256 or P-384
// key with its point in uncompressed form, or of an ML-DSA-87 key. Mirrors
// sign.ParseAttestationPublicKey.

import { fileDigest } from "./record.js";

// The algorithms a key-based signer takes (§4.7.11 Key-based signers).
export type AttestationKeyAlgorithm = "ECDSA P-256" | "ECDSA P-384" | "ML-DSA-87";

export interface AttestationPublicKey {
  // der is the SubjectPublicKeyInfo the block holds.
  der: Uint8Array;
  // id is sha256: and the lowercase hex digest of der, the identifier of the
  // signer that a lock file and a warning name.
  id: string;
  // algorithm selects how the key verifies a DSSE signature.
  algorithm: AttestationKeyAlgorithm;
}

// The SubjectPublicKeyInfo algorithm identifiers of the ML-DSA parameter
// sets (RFC 9881). A key-based signer takes ML-DSA-87 alone.
const MLDSA_OIDS: Record<string, string> = {
  "2.16.840.1.101.3.4.3.17": "ML-DSA-44",
  "2.16.840.1.101.3.4.3.18": "ML-DSA-65",
  "2.16.840.1.101.3.4.3.19": "ML-DSA-87",
};
const MLDSA87_PUBLIC_KEY_SIZE = 2592;
// The DER bytes that precede the key in the one encoding of an ML-DSA-87
// SubjectPublicKeyInfo: SEQUENCE { SEQUENCE { OID 2.16.840.1.101.3.4.3.19 }
// BIT STRING { 0x00 || key } } with no algorithm parameters (RFC 9881). A
// comparison with these bytes refuses every other encoding, such as an OID
// written with a padded subidentifier, which Go's parser refuses.
const MLDSA87_SPKI_PREFIX = Uint8Array.from(Buffer.from("30820a32300b060960864801650304031303820a2100", "hex"));
const ACCEPTED_KEYS = "a key-based signer takes an ECDSA P-256, ECDSA P-384, or ML-DSA-87 key";

// tlv reads one DER TLV at pos and returns its tag and content bounds.
function tlv(buf: Uint8Array, pos: number): { tag: number; start: number; end: number } {
  if (pos + 2 > buf.length) throw new Error("truncated");
  const tag = buf[pos];
  const first = buf[pos + 1];
  let start = pos + 2;
  let length = first;
  if (first >= 0x80) {
    const n = first & 0x7f;
    if (n === 0 || n > 4 || start + n > buf.length || buf[start] === 0) throw new Error("length");
    length = 0;
    for (let i = 0; i < n; i++) length = length * 256 + buf[start + i];
    if (length < 0x80) throw new Error("non-minimal length");
    start += n;
  }
  if (start + length > buf.length) throw new Error("truncated");
  return { tag, start, end: start + length };
}

// oidText writes the content of a DER OBJECT IDENTIFIER in dotted form.
function oidText(body: Uint8Array): string {
  const out: number[] = [];
  let value = 0;
  for (const b of body) {
    value = value * 128 + (b & 0x7f);
    if (!(b & 0x80)) {
      out.push(value);
      value = 0;
    }
  }
  const first = out[0] ?? 0;
  const head = first < 40 ? [0, first] : first < 80 ? [1, first - 40] : [2, first - 80];
  return [...head, ...out.slice(1)].join(".");
}

// spkiAlgorithm returns the algorithm OID of a SubjectPublicKeyInfo, or ""
// when it does not read.
function spkiAlgorithm(der: Uint8Array): string {
  try {
    const top = tlv(der, 0);
    const alg = tlv(der, top.start);
    const oid = tlv(der, alg.start);
    return top.tag === 0x30 && alg.tag === 0x30 && oid.tag === 0x06 ? oidText(der.subarray(oid.start, oid.end)) : "";
  } catch {
    return "";
  }
}

// checkMldsa87 checks the encoding of an ML-DSA-87 SubjectPublicKeyInfo in
// Podium code by comparing it with the fixed prefix followed by a 2592-byte
// key. The check reads no runtime algorithm, so a runtime without ML-DSA-87
// loads the policy and refuses it with config.signature_provider_unavailable
// (§7.6.3) rather than as a key that does not decode.
function checkMldsa87(der: Uint8Array): void {
  if (der.length !== MLDSA87_SPKI_PREFIX.length + MLDSA87_PUBLIC_KEY_SIZE || MLDSA87_SPKI_PREFIX.some((b, i) => der[i] !== b)) {
    throw new Error("the PEM block does not hold the DER encoding of an ML-DSA-87 key");
  }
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
// x509.MarshalPKIXPublicKey writes for an ECDSA P-256 key, an ECDSA P-384
// key, or an ML-DSA-87 key. A second block, text beside the block, a header
// line, a block that does not decode, and a key of another algorithm, curve,
// or parameter set are refused.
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
  const mldsa = MLDSA_OIDS[spkiAlgorithm(der)];
  if (mldsa !== undefined) {
    if (mldsa !== "ML-DSA-87") throw new Error(`the key is an ${mldsa} key; ${ACCEPTED_KEYS}`);
    checkMldsa87(der);
    return { der, id: await fileDigest(der), algorithm: "ML-DSA-87" };
  }
  const { createPublicKey } = await import("node:crypto");
  let key;
  try {
    key = createPublicKey({ key: Buffer.from(der), format: "der", type: "spki" });
  } catch {
    throw new Error("the PEM block holds no SubjectPublicKeyInfo that decodes");
  }
  if (key.asymmetricKeyType !== "ec") {
    throw new Error(`the key is a ${String(key.asymmetricKeyType)} key; ${ACCEPTED_KEYS}`);
  }
  const curve = key.asymmetricKeyDetails?.namedCurve;
  const algorithm: AttestationKeyAlgorithm | undefined = curve === "prime256v1" ? "ECDSA P-256" : curve === "secp384r1" ? "ECDSA P-384" : undefined;
  if (algorithm === undefined) {
    throw new Error(`the key is on the ${String(curve)} curve; ${ACCEPTED_KEYS}`);
  }
  // OpenSSL keeps the point form a key was read in, so the SPKI of the key
  // rebuilt from its coordinates is the uncompressed encoding.
  const canonical = new Uint8Array(createPublicKey({ key: key.export({ format: "jwk" }), format: "jwk" }).export({ type: "spki", format: "der" }));
  if (canonical.length !== der.length || canonical.some((b, i) => b !== der[i])) {
    throw new Error("the PEM block does not hold the DER encoding of the key with an uncompressed point");
  }
  return { der, id: await fileDigest(der), algorithm };
}
