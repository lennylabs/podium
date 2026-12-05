"""The §4.6 layer ID rule, which mirrors pkg/layer/layerid in the Go module."""

from __future__ import annotations

import re

LAYER_ID_MAX_LEN = 64
RESERVED_LAYER_ID = "overlay"
LAYER_ID_RULE = (
    "a layer ID is 1 to 64 characters, each a lowercase ASCII letter, an ASCII digit, '-', '_', or '.', "
    'begins and ends with a letter or a digit, and is not "overlay"'
)

_PATTERN = re.compile(r"[a-z0-9](?:[a-z0-9._-]{0,62}[a-z0-9])?")


def valid_layer_id(layer_id: str) -> bool:
    """Report whether layer_id meets the §4.6 layer ID rule."""
    return _PATTERN.fullmatch(layer_id) is not None and layer_id != RESERVED_LAYER_ID
