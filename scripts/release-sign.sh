#!/usr/bin/env bash
# Signs a release's SHA384SUMS with the release keys that AWS KMS holds, and
# checks that those keys are the public keys committed in the repository.
#
#   scripts/release-sign.sh check-keys
#   scripts/release-sign.sh sign <dir>
#
# check-keys fetches the public half of both KMS keys and compares each with
# the committed key under docs/assets/release-keys/. It fails when a setting
# is missing, when a committed key is still a placeholder, and when a KMS key
# differs from the committed one, so a release never publishes signatures
# that users cannot verify against the published keys.
#
# sign runs check-keys, writes <dir>/SHA384SUMS over every file in <dir>,
# signs it with the ML-DSA-87 key (EXTERNAL_MU mode, empty context) into
# SHA384SUMS.ml-dsa-87.sig and with the ECDSA P-384 key (DIGEST mode over
# its SHA-384 digest) into SHA384SUMS.p384.sig, and verifies both signatures
# and every asset against the committed keys.
#
# Settings, which the release workflow takes from repository variables:
#   RELEASE_SIGNING_AWS_ROLE_ARN   IAM role that GitHub OIDC federation assumes
#   RELEASE_SIGNING_AWS_REGION     region of both keys
#   RELEASE_SIGNING_ML_DSA_KEY_ID  ID or ARN of the ML_DSA_87 key
#   RELEASE_SIGNING_P384_KEY_ID    ID or ARN of the ECC_NIST_P384 key
# On GitHub Actions the script federates through the job's OIDC token, which
# needs `permissions: id-token: write`. Elsewhere it uses the AWS CLI's own
# credential chain. RELEASE_KEYS_DIR replaces docs/assets/release-keys for
# the script's tests.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
keys="${RELEASE_KEYS_DIR:-$repo/docs/assets/release-keys}"
mldsa_pem="$keys/podium-release-ml-dsa-87.pem"
p384_pem="$keys/podium-release-p384.pem"

fail() {
  echo "::error::release signing: $*" >&2
  exit 1
}

releasesig() {
  (cd "$repo" && go run ./tools/releasesig "$@")
}

# Every KMS call has a connection and a read deadline, and the CLI retries a
# throttled or failed call with its jittered backoff up to five attempts.
kms() {
  AWS_MAX_ATTEMPTS=5 AWS_RETRY_MODE=standard \
    aws --cli-connect-timeout 10 --cli-read-timeout 60 --region "$RELEASE_SIGNING_AWS_REGION" kms "$@"
}

require_settings() {
  local missing=()
  for v in RELEASE_SIGNING_AWS_ROLE_ARN RELEASE_SIGNING_AWS_REGION RELEASE_SIGNING_ML_DSA_KEY_ID RELEASE_SIGNING_P384_KEY_ID; do
    if [ -z "${!v:-}" ]; then
      missing+=("$v")
    fi
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    fail "the repository variables ${missing[*]} are not set; RELEASING.md describes the release signing keys"
  fi
}

# federate hands the job's OIDC token to the AWS CLI, which exchanges it for
# credentials of RELEASE_SIGNING_AWS_ROLE_ARN on each call that needs them.
federate() {
  if [ -z "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]; then
    return 0
  fi
  local token_file="${RUNNER_TEMP:-$(mktemp -d)}/release-signing-oidc-token"
  curl -fsS --max-time 30 --retry 3 --retry-all-errors \
    -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
    "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=sts.amazonaws.com" |
    python3 -c 'import json, sys; print(json.load(sys.stdin)["value"], end="")' >"$token_file" ||
    fail "could not obtain the job's OIDC token"
  export AWS_ROLE_ARN="$RELEASE_SIGNING_AWS_ROLE_ARN"
  export AWS_WEB_IDENTITY_TOKEN_FILE="$token_file"
  export AWS_ROLE_SESSION_NAME="podium-release-${GITHUB_RUN_ID:-local}"
}

# fetch_key writes the DER SubjectPublicKeyInfo of a KMS key to a file.
fetch_key() {
  local id="$1" out="$2" b64
  b64="$(kms get-public-key --key-id "$id" --query PublicKey --output text)" ||
    fail "could not read the public key of KMS key $id"
  printf '%s' "$b64" | base64 -d >"$out"
}

check_keys() {
  require_settings
  federate
  local tmp
  tmp="$(mktemp -d)"
  fetch_key "$RELEASE_SIGNING_ML_DSA_KEY_ID" "$tmp/ml-dsa-87.der"
  fetch_key "$RELEASE_SIGNING_P384_KEY_ID" "$tmp/p384.der"
  releasesig check-key -key "$mldsa_pem" -alg ml-dsa-87 -der "$tmp/ml-dsa-87.der" || fail "the ML-DSA-87 release key does not match"
  releasesig check-key -key "$p384_pem" -alg p384 -der "$tmp/p384.der" || fail "the P-384 release key does not match"
  rm -rf "$tmp"
}

# sign_blob signs a file of at most 4096 bytes and writes the signature.
sign_blob() {
  local id="$1" message="$2" type="$3" alg="$4" out="$5" b64
  b64="$(kms sign --key-id "$id" --message "fileb://$message" --message-type "$type" \
    --signing-algorithm "$alg" --query Signature --output text)" ||
    fail "KMS key $id did not sign"
  printf '%s' "$b64" | base64 -d >"$out.tmp"
  mv "$out.tmp" "$out"
}

sign() {
  local dir tmp
  [ -d "$1" ] || fail "$1 is not a directory"
  dir="$(cd "$1" && pwd)"
  check_keys
  tmp="$(mktemp -d)"
  releasesig sums "$dir"
  releasesig mu -key "$mldsa_pem" -in "$dir/SHA384SUMS" -out "$tmp/mu"
  sign_blob "$RELEASE_SIGNING_ML_DSA_KEY_ID" "$tmp/mu" EXTERNAL_MU ML_DSA_SHAKE_256 "$dir/SHA384SUMS.ml-dsa-87.sig"
  openssl dgst -sha384 -binary "$dir/SHA384SUMS" >"$tmp/digest"
  sign_blob "$RELEASE_SIGNING_P384_KEY_ID" "$tmp/digest" DIGEST ECDSA_SHA_384 "$dir/SHA384SUMS.p384.sig"
  releasesig verify -dir "$dir" -ml-dsa-87-key "$mldsa_pem" -p384-key "$p384_pem"
  rm -rf "$tmp"
}

case "${1:-}" in
  check-keys) check_keys ;;
  sign)
    [ $# -eq 2 ] || fail "usage: $0 sign <dir>"
    sign "$2"
    ;;
  *)
    echo "usage: $0 check-keys | sign <dir>" >&2
    exit 2
    ;;
esac
