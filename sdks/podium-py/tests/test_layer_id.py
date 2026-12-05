"""The §4.6 layer ID rule, mirrored from pkg/layer/layerid."""

import json
from pathlib import Path

import pytest

from podium._layer_id import valid_layer_id

_VECTORS = Path(__file__).resolve().parents[3] / "pkg" / "version" / "testdata" / "layer_ref_vectors.json"


# Spec: §4.6 (Layer IDs) — the SDK's predicate gives the answers the Go
# module and the web UI give for the shared vectors.
@pytest.mark.parametrize("ref", json.loads(_VECTORS.read_text())["valid"])
def test_valid_vectors(ref):
    assert valid_layer_id(ref)


@pytest.mark.parametrize("ref", json.loads(_VECTORS.read_text())["refuse"])
def test_refused_vectors(ref):
    assert not valid_layer_id(ref)
