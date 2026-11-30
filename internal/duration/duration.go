// Package duration reads the Go durations that Podium's settings take, such
// as PODIUM_LOCK_STALE_AFTER and the root_max_age key of a sync.yaml. Every
// reader of such a value parses it here, so the Go consumers and the
// language SDKs, which port the same parse, accept one set of values.
//
// Spec: §13.12
package duration

import (
	"errors"
	"strconv"
	"time"
)

// Parse returns the duration s names, as time.ParseDuration reads it, and
// refuses a value whose terms sum beyond the range of a time.Duration.
// time.ParseDuration adds the terms in a uint64 and compares the sum with
// 1<<63 after each addition, so two terms of exactly 1<<63 nanoseconds wrap
// the sum to zero: "9223372036854775808ns9223372036854775808ns" reads as 0s,
// which a root_max_age reads as no limit, and a later term counts from zero.
// The SDKs refuse such a value, and so does Parse.
//
// Spec: §13.12
func Parse(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if sumOverflows(s) {
		return 0, errors.New("time: invalid duration " + strconv.Quote(s))
	}
	return d, nil
}

// sumOverflows reports whether the terms of s, a value time.ParseDuration
// accepts, sum beyond 1<<63 nanoseconds. Each term is parsed alone and
// negated, because a single term of 1<<63 nanoseconds is in range only as a
// negative duration.
func sumOverflows(s string) bool {
	if s != "" && (s[0] == '+' || s[0] == '-') {
		s = s[1:]
	}
	const limit = uint64(1) << 63
	var total uint64
	for s != "" {
		end := termEnd(s)
		v, err := time.ParseDuration("-" + s[:end])
		magnitude := uint64(-(v + 1)) + 1
		// Every term of a value that parses parses alone, so err is nil;
		// were it not, the value would refuse, which fails closed.
		if err != nil || magnitude > limit-total {
			return true
		}
		total += magnitude
		s = s[end:]
	}
	return false
}

// termEnd returns the length of the first term of s: its digits and decimal
// point, then its unit, which runs to the next digit or decimal point.
func termEnd(s string) int {
	isNumber := func(c byte) bool { return c == '.' || '0' <= c && c <= '9' }
	i := 0
	for i < len(s) && isNumber(s[i]) {
		i++
	}
	for i < len(s) && !isNumber(s[i]) {
		i++
	}
	return i
}
