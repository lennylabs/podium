package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/internal/serverboot"
	"github.com/lennylabs/podium/pkg/audit"
)

// adminCmd is the entry point for the admin family of subcommands.
// Phase 16 ships:
//
//	podium admin erase <user-id> [--audit-path PATH] [--salt SALT]
//	podium admin retention [--audit-path PATH] --policy TYPE=DURATION...
//
// All operations run against the local FileSink at ~/.podium/audit.log
// unless --audit-path is supplied; the registry-wide retention path
// runs server-side as part of standalone bootstrap.
func adminCmd(args []string) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		printGroupHelp("admin", "Administer the registry: grants, audit, runtime keys, migration.", [][2]string{
			{"grant", "Grant tenant admin role to a user."},
			{"revoke", "Revoke tenant admin role from a user."},
			{"show-effective", "Print the per-layer visibility for a user identity."},
			{"erase", "GDPR right-to-erasure: purge a user's layers and redact their audit identity."},
			{"retention", "Apply audit retention policies to the local audit log."},
			{"reembed", "Re-run vector embeddings against the configured registry."},
			{"rebuild-overlap", "Recompute the semantic overlap records of every served artifact."},
			{"runtime", "Manage trusted runtime signing keys."},
			{"tenant", "Manage tenants (operator role)."},
			{"scim", "Import a SCIM directory file of an earlier release into a tenant."},
			{"migrate-to-standard", "Pump standalone state into a standard deployment."},
			{"sign-stored-rows", "Rewrite stored content hashes under the current release's rules or, once that rewrite is recorded, re-sign the rows a verification-only key verifies, signing under the registry signing key when signing is on."},
			{"signing-key", "Generate or rotate the registry signing key file."},
			{"layer-keys", "Run the per-layer key migrations that the store lacks, with no registry process of the previous release running."},
		})
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "erase":
		return adminEraseCmd(args[1:])
	case "retention":
		return adminRetentionCmd(args[1:])
	case "reembed":
		return adminReembedCmd(args[1:])
	case "rebuild-overlap":
		return adminRebuildOverlapCmd(args[1:])
	case "grant":
		return adminGrantCmd(args[1:])
	case "revoke":
		return adminRevokeCmd(args[1:])
	case "show-effective":
		return adminShowEffectiveCmd(args[1:])
	case "runtime":
		return adminRuntimeCmd(args[1:])
	case "tenant":
		return adminTenantCmd(args[1:])
	case "scim":
		return adminSCIMCmd(args[1:])
	case "migrate-to-standard":
		return adminMigrateToStandard(args[1:])
	case "sign-stored-rows":
		err := serverboot.RunSignStoredRows(context.Background(), args[1:])
		return serverboot.SignStoredRowsExitCode(os.Stderr, err)
	case "layer-keys":
		err := serverboot.RunLayerKeys(context.Background(), args[1:])
		return serverboot.LayerKeysExitCode(os.Stderr, err)
	case "signing-key":
		return adminSigningKeyCmd(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown admin subcommand: %s\n", args[0])
		return 2
	}
}

// adminGrantCmd adds an admin grant for the named user.
//
//	podium admin grant <user-id> [--registry URL]
func adminGrantCmd(args []string) int {
	fs := flag.NewFlagSet("admin grant", flag.ContinueOnError)
	setUsage(fs, "Grant tenant admin role to a user.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	fs.SetOutput(os.Stderr)
	userID, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs != 1 {
		fmt.Fprintln(os.Stderr, "usage: podium admin grant <user-id>")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	body := map[string]any{"user_id": userID}
	out, status := doJSON(*registry+"/v1/admin/grants", "POST", body)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "grant failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

// adminRevokeCmd removes an admin grant for the named user.
//
//	podium admin revoke <user-id> [--registry URL]
func adminRevokeCmd(args []string) int {
	fs := flag.NewFlagSet("admin revoke", flag.ContinueOnError)
	setUsage(fs, "Revoke tenant admin role from a user.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	fs.SetOutput(os.Stderr)
	userID, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs != 1 {
		fmt.Fprintln(os.Stderr, "usage: podium admin revoke <user-id>")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	out, status := doJSON(
		*registry+"/v1/admin/grants?user_id="+url.QueryEscape(userID),
		"DELETE", nil)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "revoke failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Fprintln(os.Stderr, "revoked")
	return 0
}

// adminShowEffectiveCmd queries the per-layer visibility for one
// user identity.
//
//	podium admin show-effective <user-id> [--group g1] [--group g2] [--registry URL]
func adminShowEffectiveCmd(args []string) int {
	fs := flag.NewFlagSet("admin show-effective", flag.ContinueOnError)
	setUsage(fs, "Print the per-layer visibility for a user identity.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	groups := stringSliceFlag{}
	fs.Var(&groups, "group", "OIDC group claim (repeatable)")
	fs.SetOutput(os.Stderr)
	userID, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs != 1 {
		fmt.Fprintln(os.Stderr, "usage: podium admin show-effective <user-id>")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	q := url.Values{}
	q.Set("user_id", userID)
	for _, g := range groups {
		q.Add("group", g)
	}
	out, status := doJSON(*registry+"/v1/admin/show-effective?"+q.Encode(), "GET", nil)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "show-effective failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

func adminReembedCmd(args []string) int {
	fs := flag.NewFlagSet("admin reembed", flag.ContinueOnError)
	setUsage(fs, "Re-run vector embeddings against the configured registry.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	artifact := fs.String("artifact", "", "specific artifact ID (optional)")
	version := fs.String("version", "", "specific version (required with --artifact)")
	onlyMissing := fs.Bool("only-missing", false, "skip artifacts that already have a vector")
	since := fs.String("since", "", "re-embed only artifacts ingested at or after this RFC3339 timestamp")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	if *since != "" {
		if _, err := time.Parse(time.RFC3339, *since); err != nil {
			fmt.Fprintf(os.Stderr, "error: --since must be an RFC3339 timestamp: %v\n", err)
			return 2
		}
	}
	q := url.Values{}
	if *artifact != "" {
		if *version == "" {
			fmt.Fprintln(os.Stderr, "error: --version is required with --artifact")
			return 2
		}
		q.Set("artifact", *artifact)
		q.Set("version", *version)
	} else {
		// Spec: §4.7 — with no flags the command runs a full tenant-wide pass; `--since` and
		// `--only-missing` scope that pass and compose.
		if *onlyMissing {
			q.Set("only_missing", "true")
		}
		if *since != "" {
			q.Set("since", *since)
		}
	}
	endpoint := *registry + "/v1/admin/reembed"
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	out, status := doJSON(endpoint, "POST", nil)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "reembed failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

// adminEraseCmd runs the §8.5 GDPR right-to-erasure. By default it calls the
// registry-side endpoint, which unregisters and purges the user's owned
// layers in the requesting tenant and redacts that tenant's audit records
// (the authenticated session identifies the invoking admin). The --local /
// --audit-path form is the offline erasure form: it rewrites any FileSink log
// in full, whatever the tenant of each record, which is the MCP local sink by
// default or the registry's PODIUM_AUDIT_LOG_PATH file, and records
// --operator on a user.erased event that names no tenant.
//
// Spec: §8.5
func adminEraseCmd(args []string) int {
	fs := flag.NewFlagSet("admin erase", flag.ContinueOnError)
	setUsage(fs, "GDPR right-to-erasure: purge a user's layers and redact their audit identity.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	auditPath := fs.String("audit-path", "", "audit log file to rewrite (default ~/.podium/audit.log; pass the registry's PODIUM_AUDIT_LOG_PATH only while the registry is stopped)")
	local := fs.Bool("local", false, "rewrite an audit log file directly instead of calling the registry")
	salt := fs.String("salt", "", "salt for the GDPR erasure tombstone (required; the offline form applies it to every record it rewrites)")
	operator := fs.String("operator", "", "invoking admin identity recorded on user.erased (required for the local-log form)")
	fs.SetOutput(os.Stderr)
	userID, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs != 1 {
		fmt.Fprintln(os.Stderr, "usage: podium admin erase <user-id>")
		return 2
	}
	// spec §8.5: an empty salt yields a guessable tombstone.
	if *salt == "" {
		fmt.Fprintln(os.Stderr, "error: --salt is required (an empty salt yields a guessable tombstone)")
		return 2
	}
	// Offline form: rewrite the audit log file directly, whatever the tenant
	// of each record.
	if *local || *auditPath != "" {
		// spec §8.5: record the invoking admin for accountability.
		if *operator == "" {
			fmt.Fprintln(os.Stderr, "error: --operator is required for the local-log erase")
			return 2
		}
		// The offline form reads only --audit-path, never
		// PODIUM_AUDIT_LOG_PATH, so its stream has no network destination.
		stream, err := openOfflineAuditFile(*auditPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open audit log: %v\n", err)
			return 1
		}
		defer stream.Shutdown()
		// The registry that writes this file must be stopped: its stream
		// chains off an in-process head and the rewrite renames a re-hashed
		// file into place, so a live registry's next append would carry a
		// stale prev_hash and raise audit.gap_detected.
		transformed, err := audit.EraseUser(context.Background(), stream, userID, *salt, *operator, nil, audit.EraseScope{Unlabeled: true})
		if err != nil {
			fmt.Fprintf(os.Stderr, "erase failed: %v\n", err)
			return 1
		}
		fmt.Printf("erased %s in %d audit events; tombstone written\n", userID, transformed)
		return 0
	}
	// Registry-side form: the endpoint purges owned layers and redacts the
	// registry audit stream; the authenticated session names the admin.
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	body := map[string]any{"user_id": userID, "salt": *salt}
	out, status := doJSON(*registry+"/v1/admin/erase", "POST", body)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "erase failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

// openOfflineAuditFile opens the file at path for an offline §8.4 or §8.5
// rewrite. The rewrite re-chains under the higher of the file's highest
// version and the process's version, which is 2 under PODIUM_AUDIT_SCHEMA=2
// or the cnsa2 profile and 1 otherwise, so an operator runs the offline forms with the
// registry's own settings. A setting other than 2 or no value is refused.
//
// Spec: §8.6 (Audit schema version), §13.12
func openOfflineAuditFile(path string) (*audit.Stream, error) {
	version, err := audit.ProcessSchema(os.Getenv(audit.SchemaEnv), cliCryptoSettings().CNSA2())
	if err != nil {
		return nil, err
	}
	return audit.OpenFile(path, audit.OpenOptions{SchemaVersion: version})
}

func adminRetentionCmd(args []string) int {
	fs := flag.NewFlagSet("admin retention", flag.ContinueOnError)
	setUsage(fs, "Apply audit retention policies to the local audit log.")
	auditPath := fs.String("audit-path", "", "audit log path (default ~/.podium/audit.log)")
	policyFlag := stringSliceFlag{}
	fs.Var(&policyFlag, "policy", "TYPE=DURATION (repeatable, e.g. artifacts.searched=720h)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if len(policyFlag) == 0 {
		fmt.Fprintln(os.Stderr, "error: at least one --policy is required")
		return 2
	}
	policies, err := parsePolicies(policyFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse --policy: %v\n", err)
		return 2
	}
	stream, err := openOfflineAuditFile(*auditPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open audit log: %v\n", err)
		return 1
	}
	defer stream.Shutdown()
	res, err := audit.Enforce(context.Background(), stream, time.Now().UTC(), policies, audit.DefaultQueryRetention())
	if err != nil {
		fmt.Fprintf(os.Stderr, "enforce failed: %v\n", err)
		return 1
	}
	fmt.Printf("retention enforced: %d audit events dropped\n", res.Dropped)
	return 0
}

func parsePolicies(flags []string) ([]audit.Policy, error) {
	out := make([]audit.Policy, 0, len(flags))
	for _, raw := range flags {
		// Accept either "TYPE=DURATION" or "TYPE=DAYS:N" / "TYPE=HOURS:N"
		// for ergonomics; default is Go's time.ParseDuration.
		i := strings.Index(raw, "=")
		if i < 0 {
			return nil, fmt.Errorf("expected TYPE=DURATION, got %q", raw)
		}
		t := raw[:i]
		val := raw[i+1:]
		dur, err := duration.Parse(val)
		if err != nil {
			// Fall back to "N days" form: "30d" → 30*24h.
			if strings.HasSuffix(val, "d") {
				n, perr := strconv.Atoi(strings.TrimSuffix(val, "d"))
				if perr == nil {
					dur = time.Duration(n) * 24 * time.Hour
					err = nil
				}
			}
			if err != nil {
				return nil, fmt.Errorf("policy %q: %w", raw, err)
			}
		}
		out = append(out, audit.Policy{Type: audit.EventType(t), MaxAge: dur})
	}
	return out, nil
}
