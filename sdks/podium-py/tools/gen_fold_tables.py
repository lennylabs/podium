"""Write ``podium/_fold_tables.py`` from the Unicode Character Database.

Spec: §6.6.1 (Folded form)

The folded form of the output ownership rule is NFC(casefold(NFD(x))) with
the full case folding of ``CaseFolding.txt`` (status C and F), over the data
of one pinned Unicode version. The SDK carries its own table so the result
follows neither the ``unicodedata`` module of the interpreter nor any other
library. The table holds the full case folding, the full canonical
decompositions, the canonical combining classes, and the primary composites,
which is what ``tools/foldgen`` writes for the Go consumers.

Run it with the directory that holds ``UnicodeData.txt``, ``CaseFolding.txt``,
and ``DerivedNormalizationProps.txt`` of the pinned version, which
https://www.unicode.org/Public/17.0.0/ucd/ serves::

    python tools/gen_fold_tables.py --ucd <dir> --out podium/_fold_tables.py

The script refuses files of another version, so the table and
``test/vectors/fold.json`` change together.
"""

from __future__ import annotations

import argparse
import os
import sys

PINNED_VERSION = "17.0.0"

HANGUL_BASE = 0xAC00
HANGUL_COUNT = 11172


def _data_lines(path: str):
    with open(path, encoding="utf-8") as fh:
        first = fh.readline()
        if PINNED_VERSION not in first and not path.endswith("UnicodeData.txt"):
            sys.exit(f"{path}: the first line names no {PINNED_VERSION}: {first.strip()!r}")
        fh.seek(0)
        for raw in fh:
            line = raw.split("#", 1)[0].strip()
            if line:
                yield line


def _code_range(field: str) -> range:
    lo, _, hi = field.strip().partition("..")
    return range(int(lo, 16), int(hi or lo, 16) + 1)


def read_unicode_data(path: str) -> tuple[dict[int, list[int]], dict[int, int]]:
    """Return the canonical single-step decompositions and the non-zero CCCs."""
    decomp: dict[int, list[int]] = {}
    ccc: dict[int, int] = {}
    first_of_range = None
    for line in _data_lines(path):
        f = line.split(";")
        cp = int(f[0], 16)
        if f[1].endswith(", First>"):
            first_of_range = cp
            continue
        cps = range(first_of_range, cp + 1) if f[1].endswith(", Last>") else (cp,)
        first_of_range = None
        for c in cps:
            if int(f[3]):
                ccc[c] = int(f[3])
            if f[5] and not f[5].startswith("<"):
                decomp[c] = [int(x, 16) for x in f[5].split()]
    return decomp, ccc


def read_case_folding(path: str) -> dict[int, str]:
    fold: dict[int, str] = {}
    for line in _data_lines(path):
        code, status, mapping = (x.strip() for x in line.split(";")[:3])
        if status in ("C", "F"):
            fold[int(code, 16)] = "".join(chr(int(x, 16)) for x in mapping.split())
    return fold


# The dotted capital I (U+0130) and the dotless small i (U+0131) fold to
# ``i``. CaseFolding.txt folds them only under its Turkic status T, or U+0130
# to ``i`` and a combining dot under status F, so a name that a file system
# compares without that dot would otherwise escape the comparison. The fold
# decomposes U+0130 before it reads this table, and podium/_fold.py drops the
# combining dot above of an ``i``; the entries keep the table total for both.
EXTRA_FOLDS = {0x0130: "i", 0x0131: "i"}


def read_composition_exclusions(path: str) -> set[int]:
    out: set[int] = set()
    for line in _data_lines(path):
        f = [x.strip() for x in line.split(";")]
        if len(f) >= 2 and f[1] == "Full_Composition_Exclusion":
            out.update(_code_range(f[0]))
    return out


def full_decomposition(cp: int, single: dict[int, list[int]], ccc: dict[int, int]) -> list[int]:
    """Return the full canonical decomposition of cp in canonical order."""
    out: list[int] = []

    def expand(c: int) -> None:
        if c in single:
            for d in single[c]:
                expand(d)
        else:
            out.append(c)

    expand(cp)
    # Canonical ordering: a stable sort of each run of non-starters by CCC.
    i = 0
    while i < len(out):
        if ccc.get(out[i], 0) == 0:
            i += 1
            continue
        j = i
        while j < len(out) and ccc.get(out[j], 0) != 0:
            j += 1
        out[i:j] = sorted(out[i:j], key=lambda c: ccc.get(c, 0))
        i = j
    return out


def build(ucd: str):
    single, ccc = read_unicode_data(os.path.join(ucd, "UnicodeData.txt"))
    fold = read_case_folding(os.path.join(ucd, "CaseFolding.txt"))
    fold.update(EXTRA_FOLDS)
    excluded = read_composition_exclusions(os.path.join(ucd, "DerivedNormalizationProps.txt"))
    decomp: dict[int, str] = {}
    for cp in single:
        if HANGUL_BASE <= cp < HANGUL_BASE + HANGUL_COUNT:
            continue
        decomp[cp] = "".join(chr(c) for c in full_decomposition(cp, single, ccc))
    compose: dict[tuple[int, int], int] = {}
    for cp, d in single.items():
        if len(d) == 2 and cp not in excluded:
            compose[(d[0], d[1])] = cp
    return fold, decomp, ccc, compose


def _lit(s: str) -> str:
    return '"' + "".join(c if " " <= c <= "~" and c not in '"\\' else f"\\U{ord(c):08x}" if ord(c) > 0xFFFF else f"\\u{ord(c):04x}" if ord(c) > 0x7F or c < " " else "\\" + c for c in s) + '"'


def render(fold, decomp, ccc, compose) -> str:
    out = [
        f"# Code generated by tools/gen_fold_tables.py from the Unicode {PINNED_VERSION} UCD. DO NOT EDIT.",
        '"""The tables of the folded form (spec §6.6.1) at the pinned Unicode version."""',
        "",
        f'UNICODE_VERSION = "{PINNED_VERSION}"',
        "",
        "# The full case folding (CaseFolding.txt status C and F, and U+0130 and\n# U+0131 to i) where it differs.",
        "FOLD_CASE: dict[int, str] = {",
    ]
    out += [f"    0x{cp:04X}: {_lit(fold[cp])}," for cp in sorted(fold)]
    out += ["}", "", "# The full canonical decomposition of a code point other than a Hangul", "# syllable, where it differs.", "DECOMP: dict[int, str] = {"]
    out += [f"    0x{cp:04X}: {_lit(decomp[cp])}," for cp in sorted(decomp)]
    out += ["}", "", "# The canonical combining class where it is not zero.", "CCC: dict[int, int] = {"]
    out += [f"    0x{cp:04X}: {ccc[cp]}," for cp in sorted(ccc)]
    out += ["}", "", "# The primary composite of a pair, Hangul syllables apart.", "COMPOSE: dict[tuple[int, int], int] = {"]
    out += [f"    (0x{a:04X}, 0x{b:04X}): 0x{compose[(a, b)]:04X}," for a, b in sorted(compose)]
    out += ["}", ""]
    return "\n".join(out)


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument("--ucd", required=True, help="directory of the UCD files of the pinned version")
    p.add_argument("--out", required=True, help="path of the table to write")
    args = p.parse_args()
    with open(args.out, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(render(*build(args.ucd)))


if __name__ == "__main__":
    main()
