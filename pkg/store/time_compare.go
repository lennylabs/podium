package store

import "time"

// SQLite stores a timestamp as time.RFC3339Nano text, which drops the
// trailing zeros of the fraction, so the text of two times in one second does
// not sort as the times do: "…:00.12Z" sorts after "…:00.120000001Z". A
// comparison with a cutoff therefore reads both sides at a fixed width: the
// column through sqliteTimeKey, the bound through sqliteTimeBound. Postgres
// stores TIMESTAMPTZ and compares times directly.

// sqliteFixedTimeLayout is the fixed-width form a SQLite comparison reads a
// time in: seconds, then nine fraction digits, in UTC.
const sqliteFixedTimeLayout = "2006-01-02T15:04:05.000000000"

// timeKey returns the SQL expression that reads the RFC3339Nano text column
// col at a fixed width for the dialect, so it compares with timeBound in time
// order. Every stored value is UTC with the zone Z.
func timeKey(dialect, col string) string {
	if dialect != `?` {
		return col
	}
	return `(substr(` + col + `, 1, 19) || '.' || substr(rtrim(substr(` + col + `, 21), 'Z') || '000000000', 1, 9))`
}

// timeBound returns the bound value a comparison with timeKey takes for the
// dialect.
func timeBound(dialect string, t time.Time) any {
	if dialect != `?` {
		return t.UTC()
	}
	return t.UTC().Format(sqliteFixedTimeLayout)
}
