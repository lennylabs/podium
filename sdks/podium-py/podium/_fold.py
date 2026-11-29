"""The folded form of the output ownership rule.

Spec: §6.6.1 (Folded form)

Paths and entry names of output units are compared in a folded form. Each
path segment loses the code points that HFS+ ignores and its trailing ``.``
and space characters, and is then folded to NFC(casefold(NFD(x))) with the
full case folding of ``CaseFolding.txt`` (status C and F), U+0131 folded to
``i``, and the combining dot above of an ``i`` dropped after the folding. The fold reads
the table that ``tools/gen_fold_tables.py`` generates from the pinned Unicode
version, so the result follows neither the ``unicodedata`` module of the
interpreter nor any other library: an interpreter of another Unicode version
would fold a code point that is unassigned in its data, such as U+A7CB under
Unicode 15.0.0, to itself. ``test/vectors/fold.json`` pins the result
against the Go consumers. A code point that is unassigned in the pinned
version is in no table, so it folds to itself.
"""

from __future__ import annotations

from ._fold_tables import CCC, COMPOSE, DECOMP, FOLD_CASE, UNICODE_VERSION

__all__ = ["UNICODE_VERSION", "fold_name", "fold_path"]

_HANGUL_S_BASE = 0xAC00
_HANGUL_L_BASE = 0x1100
_HANGUL_V_BASE = 0x1161
_HANGUL_T_BASE = 0x11A7
_HANGUL_L_COUNT = 19
_HANGUL_V_COUNT = 21
_HANGUL_T_COUNT = 28
_HANGUL_N_COUNT = _HANGUL_V_COUNT * _HANGUL_T_COUNT
_HANGUL_S_COUNT = _HANGUL_L_COUNT * _HANGUL_N_COUNT

# The code points HFS+ ignores in a name (§4.2).
_HFS_IGNORED = frozenset(
    [*range(0x200C, 0x2010), *range(0x202A, 0x202F), *range(0x206A, 0x2070), 0xFEFF]
)


def fold_path(path: str) -> str:
    """Return the folded form of a slash-separated path, segment by segment.

    Spec: §6.6.1 (Folded form)
    """
    return "/".join(fold_name(seg) for seg in path.split("/"))


def fold_name(seg: str) -> str:
    """Return the folded form of one path segment or entry name level.

    Spec: §6.6.1 (Folded form)
    """
    seg = "".join(ch for ch in seg if ord(ch) not in _HFS_IGNORED).rstrip(". ")
    if seg.isascii() and not any("A" <= ch <= "Z" for ch in seg):
        return seg
    folded: list[int] = []
    for cp in _decompose([ord(ch) for ch in seg]):
        mapped = FOLD_CASE.get(cp)
        if mapped is None:
            folded.append(cp)
        else:
            folded.extend(ord(ch) for ch in mapped)
    return _compose(_drop_dot_after_i(_decompose(folded)))


def _drop_dot_after_i(cps: list[int]) -> list[int]:
    """Drop a U+0307 combining dot above in the After_I condition.

    U+0130 decomposes to ``I`` and U+0307, which case folding turns into
    ``i`` and the dot, and the NTFS upcase table resolves U+0130, ``I`` with
    the dot, and ``i`` with the dot to one name with ``i``. On the
    decomposed, case-folded, canonically ordered sequence, a U+0307 is
    dropped when it follows an ``i`` with no character of canonical
    combining class 0 or 230 between them, which is the After_I condition of
    Unicode. A mark of another class commutes with the dot, so every
    canonically equivalent spelling folds alike, and ``i`` U+0301 U+0307
    keeps its dot, because U+0301 is of class 230. A dropped dot is no
    character between them, so ``i`` U+0307 U+0307 and U+0130 U+0307 fold to
    ``i`` too.
    """
    out: list[int] = []
    starter_i = False
    for cp in cps:
        ccc = CCC.get(cp, 0)
        if ccc == 0:
            starter_i = cp == 0x69
        elif starter_i and cp == 0x0307:
            # A dropped dot blocks nothing, so a second U+0307 after the
            # same i is dropped too, and the fold is idempotent.
            continue
        elif ccc == 230:
            starter_i = False
        out.append(cp)
    return out


def _decompose(cps: list[int]) -> list[int]:
    """Return the full canonical decomposition of cps in canonical order."""
    out: list[int] = []
    for cp in cps:
        if _HANGUL_S_BASE <= cp < _HANGUL_S_BASE + _HANGUL_S_COUNT:
            idx = cp - _HANGUL_S_BASE
            out.append(_HANGUL_L_BASE + idx // _HANGUL_N_COUNT)
            out.append(_HANGUL_V_BASE + idx % _HANGUL_N_COUNT // _HANGUL_T_COUNT)
            if idx % _HANGUL_T_COUNT:
                out.append(_HANGUL_T_BASE + idx % _HANGUL_T_COUNT)
            continue
        d = DECOMP.get(cp)
        if d is None:
            out.append(cp)
        else:
            out.extend(ord(ch) for ch in d)
    _reorder(out)
    return out


def _reorder(cps: list[int]) -> None:
    """Sort each run of non-starters by combining class, stably, in place."""
    i = 0
    while i < len(cps):
        if not CCC.get(cps[i]):
            i += 1
            continue
        j = i
        while j < len(cps) and CCC.get(cps[j]):
            j += 1
        cps[i:j] = sorted(cps[i:j], key=lambda cp: CCC[cp])
        i = j


def _compose(cps: list[int]) -> str:
    """Apply the canonical composition algorithm to a decomposed sequence."""
    out: list[int] = []
    starter = -1
    last_ccc = 0
    for cp in cps:
        ccc = CCC.get(cp, 0)
        if starter >= 0 and (last_ccc < ccc or (last_ccc == 0 and len(out) - 1 == starter)):
            composite = _compose_pair(out[starter], cp)
            if composite is not None:
                out[starter] = composite
                continue
        if ccc == 0:
            starter = len(out)
        last_ccc = ccc
        out.append(cp)
    return "".join(chr(cp) for cp in out)


def _compose_pair(a: int, b: int) -> int | None:
    """Return the primary composite of a and b, or None."""
    if _HANGUL_L_BASE <= a < _HANGUL_L_BASE + _HANGUL_L_COUNT and _HANGUL_V_BASE <= b < _HANGUL_V_BASE + _HANGUL_V_COUNT:
        return _HANGUL_S_BASE + ((a - _HANGUL_L_BASE) * _HANGUL_V_COUNT + (b - _HANGUL_V_BASE)) * _HANGUL_T_COUNT
    if (
        _HANGUL_S_BASE <= a < _HANGUL_S_BASE + _HANGUL_S_COUNT
        and (a - _HANGUL_S_BASE) % _HANGUL_T_COUNT == 0
        and _HANGUL_T_BASE < b < _HANGUL_T_BASE + _HANGUL_T_COUNT
    ):
        return a + (b - _HANGUL_T_BASE)
    return COMPOSE.get((a, b))
