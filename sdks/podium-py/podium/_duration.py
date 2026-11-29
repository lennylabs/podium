"""Go's duration syntax, which the attestation settings take (§13.12)."""

from __future__ import annotations

# Go's time.ParseDuration units in nanoseconds.
_UNITS = {"ns": 1, "us": 10**3, "µs": 10**3, "μs": 10**3, "ms": 10**6, "s": 10**9, "m": 60 * 10**9, "h": 3600 * 10**9}
_DIGITS = "0123456789"
_LIMIT = 1 << 63


def _leading_int(s: str) -> tuple[int, str]:
    """Consume the leading digits of s (leadingInt), refusing a value above 1<<63."""
    i, x = 0, 0
    while i < len(s) and s[i] in _DIGITS:
        if x > _LIMIT // 10:
            raise OverflowError
        x = x * 10 + int(s[i])
        if x > _LIMIT:
            raise OverflowError
        i += 1
    return x, s[i:]


def _leading_fraction(s: str) -> tuple[int, float, str]:
    """Consume the leading digits of a fraction (leadingFraction).

    Digits past the precision that Go keeps are consumed and dropped.
    """
    i, x, scale, overflow = 0, 0, 1.0, False
    while i < len(s) and s[i] in _DIGITS:
        if not overflow:
            y = x * 10 + int(s[i])
            if x > (_LIMIT - 1) // 10 or y > _LIMIT:
                overflow = True
            else:
                x, scale = y, scale * 10
        i += 1
    return x, scale, s[i:]


def _parse_ns(text: str) -> int:
    s = text
    neg = False
    if s and s[0] in "+-":
        neg = s[0] == "-"
        s = s[1:]
    if s == "0":
        return 0
    if not s:
        raise ValueError
    total = 0
    while s:
        if s[0] != "." and s[0] not in _DIGITS:
            raise ValueError
        before = len(s)
        v, s = _leading_int(s)
        pre = before != len(s)
        f, scale, post = 0, 1.0, False
        if s[:1] == ".":
            s = s[1:]
            before = len(s)
            f, scale, s = _leading_fraction(s)
            post = before != len(s)
        if not pre and not post:
            raise ValueError
        i = 0
        while i < len(s) and s[i] != "." and s[i] not in _DIGITS:
            i += 1
        unit = _UNITS.get(s[:i]) if i else None
        if unit is None:
            raise ValueError
        s = s[i:]
        if v > _LIMIT // unit:
            raise OverflowError
        v *= unit
        if f > 0:
            v += int(float(f) * (float(unit) / scale))
            if v > _LIMIT:
                raise OverflowError
        total += v
        if total > _LIMIT:
            raise OverflowError
    if neg:
        return -total
    if total > _LIMIT - 1:
        raise OverflowError
    return total


def parse_duration_ns(text: str) -> int:
    """Parse a Go duration such as ``1m30s`` and return nanoseconds.

    This is Go's ``time.ParseDuration``, its overflow included: a value
    outside the range of a Go ``time.Duration``, such as ``3000000h``, is
    refused as Go refuses it. Raises ``ValueError`` for a value Go refuses.
    """
    try:
        return _parse_ns(text)
    except (OverflowError, ValueError):
        raise ValueError(f"invalid duration {text!r}") from None


def parse_duration(text: str) -> float:
    """Parse a Go duration such as ``1m30s`` and return seconds.

    Raises ``ValueError`` for a value Go's ``time.ParseDuration`` refuses.
    """
    return parse_duration_ns(text) / 1e9
