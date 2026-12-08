"""The §6.10 codes and constraints of the consumer procedure of §4.7.11.

Spec: §4.7.11, §6.6.1, §6.6.2, §6.10

A refusal raises ``AttestationFailure``, a ``RegistryError`` whose
``details`` carry the ``constraint``. Its message is Podium's own text and
holds no string taken from a bundle or from a registry-asserted member. A
failure that the ``warn`` mode reports is raised through ``warnings.warn``
with the category ``AttestationWarning`` and the warning text of §4.7.11,
which names the requested ID, the code, and the constraint alone.
"""

from __future__ import annotations

from ._errors import RegistryError

CODE_REQUEST_MISMATCH = "materialize.request_mismatch"
CODE_ATTESTATION_MISSING = "materialize.attestation_missing"
CODE_ATTESTATION_INVALID = "materialize.attestation_invalid"
CODE_ATTESTATION_UNTRUSTED = "materialize.attestation_untrusted"
CODE_ATTESTATION_MISMATCH = "materialize.attestation_mismatch"
CODE_ATTESTATION_ROOT_STALE = "materialize.attestation_root_stale"
CODE_POLICY_UNAVAILABLE = "config.attestation_policy_unavailable"
CODE_REGISTRY_UNREACHABLE = "network.registry_unreachable"
CODE_OUTPUT_CONFLICT = "materialize.output_conflict"
CODE_CONFIG_INVALID = "config.invalid"

C_ID = "id"
C_VERSION = "version"
C_CONTENT_HASH = "content_hash"
C_CONTENT_DIGEST = "content_digest"
C_DELIVERY_RECORD = "delivery_record"
C_LAYER = "layer"
C_BATCH_ENTRY = "batch_entry"
C_ID_FORM = "id_form"
C_RESOURCE_PATH = "resource_path"
C_DOCUMENT_SLOT = "document_slot"
C_DERIVED_FIELD = "derived_field"
C_ASSIGNED_VERSION = "assigned_version"
C_SUBJECT = "subject"
C_PREDICATE_TYPE = "predicate_type"
C_REFERENCES = "references"
C_LIMITS = "limits"
C_FETCH = "fetch"
C_SIGNER = "signer"
C_NO_RULE = "no_rule"
C_NO_REQUIREMENTS = "no_requirements"
C_USER_RULE = "user_rule"
C_OVERLAY = "overlay"
C_FILE = "file"
C_ENTRY = "entry"
C_DIRECTORY = "directory"
C_RECORD = "record"
C_RESERVED_PATH = "reserved_path"
C_RECORDED_PATH = "recorded_path"


class AttestationWarning(UserWarning):
    """The category of a failure that the ``warn`` mode reports (§4.7.11)."""


class AttestationFailure(RegistryError):
    """A refusal of the §4.7.11 consumer procedure or the §6.6.1 rule.

    ``code`` is the §6.10 code and ``constraint`` the ``details.constraint``
    value, empty when the code carries none.
    """

    def __init__(self, code: str, constraint: str = "", detail: str = "") -> None:
        message = detail or code
        details = {"constraint": constraint} if constraint else {}
        super().__init__(code, message, details=details)
        self.constraint = constraint

    def warning_text(self, requested_id: str) -> str:
        """Return the §4.7.11 warning text of the failure for requested_id."""
        if not self.constraint:
            return f"{requested_id}: {self.code}"
        return f"{requested_id}: {self.code} (constraint {self.constraint})"


def fail(code: str, constraint: str = "", detail: str = "") -> AttestationFailure:
    """Build an ``AttestationFailure``."""
    return AttestationFailure(code, constraint, detail)


def policy_unavailable(detail: str) -> AttestationFailure:
    """Build the ``config.attestation_policy_unavailable`` failure of a policy load."""
    return AttestationFailure(CODE_POLICY_UNAVAILABLE, "", detail)
