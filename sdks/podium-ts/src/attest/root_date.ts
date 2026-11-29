// EMBEDDED_ROOT_DATE is the release date of this SDK, in RFC 3339, from which
// the age of the embedded public-good root counts (spec §4.7.11 Maximum age,
// §7.6.3). The release workflow writes it before it publishes the package.
// A checkout carries no date, and a root of unknown age exceeds every
// maximum age, as the root of a Go binary built from source does.
export const EMBEDDED_ROOT_DATE = "";
