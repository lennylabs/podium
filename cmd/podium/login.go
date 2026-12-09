package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/sync"
)

// loginTimeout bounds the whole device-code flow. spec: §7.7 — login
// polls "until the user completes the flow or a 10-minute timeout
// elapses". Overridable in tests.
var loginTimeout = 10 * time.Minute

// loginCmd resolves the registry from the merged config, discovers the
// IdP from the registry (unless overridden), runs the §6.3 OAuth Device
// Code flow under a 10-minute deadline, and caches the access + refresh
// tokens in the OS keychain keyed by registry URL. spec: §7.7.
func loginCmd(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	setUsage(fs, "Authenticate against the resolved registry via the OAuth device-code flow.")
	registry := fs.String("registry", "", "registry URL (resolved from the merged config when unset)")
	issuer := fs.String("issuer", os.Getenv("PODIUM_OAUTH_AUTHORIZATION_ENDPOINT"), "OAuth device endpoint (overrides registry discovery)")
	tokenURL := fs.String("token-url", os.Getenv("PODIUM_OAUTH_TOKEN_URL"), "OAuth token endpoint")
	clientID := fs.String("client-id", envDefault("PODIUM_OAUTH_CLIENT_ID", "podium-cli"), "OAuth client ID")
	audience := fs.String("audience", os.Getenv("PODIUM_OAUTH_AUDIENCE"), "audience claim for the issued token")
	scopes := fs.String("scopes", "openid profile email groups", "space-separated OAuth scopes")
	noBrowser := fs.Bool("no-browser", false, "don't auto-open the verification URL")
	jsonOut := fs.Bool("json", false, "suppress the human prompt and emit a structured auth.device_code_pending event on stderr")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}

	// resolve the registry from --registry, PODIUM_REGISTRY,
	// then the merged sync.yaml.
	reg, err := resolveClientRegistry(*registry)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}

	// login is a no-op when the registry needs no auth (a
	// filesystem path or the standalone server). Print a notice and exit.
	if isNoAuthRegistry(reg) {
		fmt.Fprintf(os.Stderr, "%s requires no authentication; nothing to do.\n", reg)
		return 0
	}

	client := consumerClient(reg, outbound.WithTimeout(30*time.Second), outbound.WithOtherSurface(cryptoprofile.Identity))

	// discover the IdP from the registry when --issuer is unset.
	deviceURL := *issuer
	tokURL := *tokenURL
	if deviceURL == "" {
		dev, tok, derr := discoverIdP(reg, client)
		if derr != nil {
			fmt.Fprintf(os.Stderr, "error: could not discover the identity provider from %s: %v; pass --issuer\n", reg, derr)
			return 2
		}
		deviceURL = dev
		if tokURL == "" {
			tokURL = tok
		}
	}
	if tokURL == "" {
		tokURL = guessTokenURL(deviceURL)
	}

	flow := identity.DeviceCodeFlow{
		DeviceAuthURL: deviceURL,
		TokenURL:      tokURL,
		ClientID:      *clientID,
		Scopes:        splitOn(*scopes),
		Audience:      *audience,
		Client:        client,
	}

	// bound the whole flow to the 10-minute deadline.
	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	defer cancel()

	auth, err := flow.Initiate(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "device authorization: %v\n", err)
		return 1
	}
	target := auth.VerificationURLComplete
	if target == "" {
		target = auth.VerificationURL
	}
	if *jsonOut {
		// §6.3: under --json the human prompt is suppressed and replaced with a
		// structured auth.device_code_pending event emitted on stderr.
		emitDeviceCodePending(os.Stderr, auth)
	} else {
		fmt.Fprintln(os.Stderr, "Visit:", auth.VerificationURL)
		fmt.Fprintln(os.Stderr, "User code:", auth.UserCode)
		if auth.VerificationURLComplete != "" {
			fmt.Fprintln(os.Stderr, "Direct link:", auth.VerificationURLComplete)
		}
	}
	// Auto-open the verification URL unless suppressed. PODIUM_NO_BROWSER is
	// the env-var form of --no-browser, for headless and CI environments (and
	// the test suite) where launching the system browser is unwanted.
	if !*noBrowser && !browserSuppressed() {
		openBrowser(target)
	}

	tokens, err := flow.Poll(ctx, auth)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintf(os.Stderr, "login timed out after %s%s\n", loginTimeout, lastPollNote(err))
		} else {
			fmt.Fprintf(os.Stderr, "token polling: %v\n", err)
		}
		return 1
	}

	store := identity.KeychainStore{Service: envDefault("PODIUM_TOKEN_KEYCHAIN_NAME", "podium")}
	if err := saveTokens(store, reg, tokens); err != nil {
		fmt.Fprintf(os.Stderr, "save token: %v\n", err)
		return 1
	}
	// §6.3: under --json the human success chatter is suppressed; the exit
	// code reports the outcome to a machine caller.
	if !*jsonOut {
		if id := decodeIdentity(tokens.IDToken); id != "" {
			fmt.Fprintln(os.Stderr, "Logged in as:", id)
		}
		fmt.Fprintln(os.Stderr, "Login successful; token saved to keychain.")
	}
	return 0
}

// resolveClientRegistry resolves the registry for login from --registry,
// then PODIUM_REGISTRY, then the merged sync.yaml's defaults.registry.
// spec: §7.7.
func resolveClientRegistry(flagVal string) (string, error) {
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	return resolveClientRegistryAt(flagVal, cwd, home)
}

func resolveClientRegistryAt(flagVal, cwd, home string) (string, error) {
	reg := flagVal
	if reg == "" {
		reg = os.Getenv("PODIUM_REGISTRY")
	}
	if reg == "" {
		merged, _, err := sync.LoadMergedConfig(cwd, home)
		if err == nil && merged != nil {
			reg = merged.Defaults.Registry
		}
	}
	if reg == "" {
		return "", fmt.Errorf("no registry configured: pass --registry, set PODIUM_REGISTRY, or run `podium init`")
	}
	return reg, nil
}

// isNoAuthRegistry reports whether the resolved registry needs no
// authentication: a filesystem path (no http/https scheme) or the
// standalone server. spec: §7.7.
func isNoAuthRegistry(reg string) bool {
	if !strings.HasPrefix(reg, "http://") && !strings.HasPrefix(reg, "https://") {
		return true
	}
	return reg == "http://127.0.0.1:8080" || reg == "http://localhost:8080"
}

// discoverIdP fetches the registry's RFC 8414 authorization-server
// metadata and returns its device-authorization and token endpoints.
// spec: §7.7 — the issuer flags become optional overrides.
func discoverIdP(registry string, client *http.Client) (deviceURL, tokenURL string, err error) {
	u := strings.TrimRight(registry, "/") + "/.well-known/oauth-authorization-server"
	resp, err := client.Get(u)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("metadata endpoint returned HTTP %d", resp.StatusCode)
	}
	var meta struct {
		DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
		TokenEndpoint               string `json:"token_endpoint"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		return "", "", err
	}
	if meta.DeviceAuthorizationEndpoint == "" {
		return "", "", fmt.Errorf("metadata has no device_authorization_endpoint")
	}
	return meta.DeviceAuthorizationEndpoint, meta.TokenEndpoint, nil
}

// browserSuppressed reports whether PODIUM_NO_BROWSER disables the login
// browser auto-open. It accepts the usual truthy values (true/1/yes/on) so a
// headless or CI environment, or the test suite, can suppress the launch
// without passing --no-browser to every invocation.
func browserSuppressed() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PODIUM_NO_BROWSER"))) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

// deviceCodePendingEvent is the §6.10 structured envelope emitted on stderr by
// `podium login --json` in place of the human device-code prompt (§6.3). The
// details carry the verification URL and user code a machine caller surfaces to
// the user. The event is retryable because the caller polls until the user
// completes the flow.
type deviceCodePendingEvent struct {
	Code            string            `json:"code"`
	Message         string            `json:"message"`
	Details         map[string]string `json:"details"`
	Retryable       bool              `json:"retryable"`
	SuggestedAction string            `json:"suggested_action"`
}

// emitDeviceCodePending writes the auth.device_code_pending event to w as one
// JSON line. spec: §6.3 (the --json prompt replacement) / §6.10 (envelope).
func emitDeviceCodePending(w io.Writer, auth *identity.DeviceAuth) {
	details := map[string]string{
		"verification_uri": auth.VerificationURL,
		"user_code":        auth.UserCode,
	}
	if auth.VerificationURLComplete != "" {
		details["verification_uri_complete"] = auth.VerificationURLComplete
	}
	ev := deviceCodePendingEvent{
		Code:            "auth.device_code_pending",
		Message:         "Authorize this device to complete login.",
		Details:         details,
		Retryable:       true,
		SuggestedAction: "Visit the verification URI and enter the user code to complete the device-code flow.",
	}
	// Best-effort: a stderr write failure does not change the login outcome.
	_ = json.NewEncoder(w).Encode(ev)
}

// openBrowser best-effort opens url in the system browser. It never
// blocks and ignores launch failures. spec: §6.3 — login "attempts to open
// the URL in the system browser (via open on macOS, xdg-open on Linux, start
// on Windows)".
func openBrowser(url string) {
	cmd := browserCommand(runtime.GOOS, url)
	if cmd == nil {
		return
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	_ = cmd.Start()
}

// browserCommand returns the per-OS command that opens url in the system
// browser, or nil when url is empty. spec: §6.3 names open (macOS), xdg-open
// (Linux), and start (Windows). On Windows, start is a cmd builtin, so it is
// invoked as `cmd /c start "" <url>`; the empty first argument is start's
// window-title placeholder, which keeps a URL containing & or spaces from
// being parsed as the title.
func browserCommand(goos, url string) *exec.Cmd {
	if url == "" {
		return nil
	}
	switch goos {
	case "darwin":
		return exec.Command("open", url)
	case "windows":
		return exec.Command("cmd", "/c", "start", "", url)
	default:
		return exec.Command("xdg-open", url)
	}
}

// saveTokens persists the access token (under the registry label) and,
// when present, the refresh token (under identity.RefreshLabel). spec: §7.7
// — cache the access + refresh tokens for silent renewal.
func saveTokens(store identity.TokenStore, registry string, tokens *identity.Tokens) error {
	if err := store.Save(registry, tokens.AccessToken); err != nil {
		return err
	}
	if tokens.RefreshToken != "" {
		if err := store.Save(identity.RefreshLabel(registry), tokens.RefreshToken); err != nil {
			return err
		}
	}
	return nil
}

// decodeIdentity extracts sub, email, and OIDC groups from an ID token's
// payload for the success message. It returns "" for an absent or
// malformed token. spec: §7.7 — print the resolved identity.
func decodeIdentity(idToken string) string {
	if idToken == "" {
		return ""
	}
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		payload, err = base64.StdEncoding.DecodeString(parts[1])
		if err != nil {
			return ""
		}
	}
	// Spec: §7.7 — the claims are read as the registry reads them, so a claim
	// of an unexpected type leaves that field out rather than suppressing the
	// whole identity line.
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	sub, _ := claims["sub"].(string)
	email, _ := claims["email"].(string)
	sub, email = printableClaim(sub), printableClaim(email)
	var b strings.Builder
	add := func(s string) {
		if s == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString(s)
	}
	if sub != "" {
		add("sub=" + sub)
	}
	if email != "" {
		// §4.6: the registry matches only an email the identity provider
		// marked verified, so an unverified one is shown as such rather
		// than as part of the identity the registry will use.
		if identity.EmailVerified(claims["email_verified"]) {
			add("email=" + email)
		} else {
			add("email=" + email + " (unverified)")
		}
	}
	if groups := identity.GroupsFromClaim(claims["groups"]); len(groups) > 0 {
		printed := make([]string, len(groups))
		for i, g := range groups {
			printed[i] = printableGroup(g)
		}
		add("groups=" + strings.Join(printed, ","))
	}
	return b.String()
}

// printableClaim returns a claim value for the identity line. A value is
// returned unchanged when claimPrintsAsIs reports true: it is valid UTF-8,
// does not begin with a combining mark, and holds no rune for which
// claimRuneForcesQuote reports true. Any other value is returned
// double-quoted: the double quote and the backslash are escaped with a
// backslash, an invalid byte is written as \xNN, every other listed rune
// except the ASCII space is written as a backslash escape, and the ASCII space
// and every unlisted rune are written as they are. An unquoted value thus
// holds no space, double quote, or backslash, so it reads as one field and
// cannot imitate a quoted value or another field such as "groups=admins".
//
// The list is a fixed set of characters, categories, and properties rather
// than a test of how a terminal renders a rune, because rendering depends on
// the font: some characters that render blank in some fonts, such as U+1D159
// and U+16FE4, are not listed and print as they are. Quoting does not keep
// look-alike letters of another script from making two values look the same.
// The registry records such a sub or email as it is, so the value is escaped
// rather than dropped.
//
// Spec: §7.7 (Printed identity)
func printableClaim(v string) string {
	if claimPrintsAsIs(v) {
		return v
	}
	return quoteClaim(v)
}

// printableGroup returns a group name for the identity line: as
// printableClaim returns a value, and quoted as well when it holds a comma,
// because the line joins group names with commas and an unquoted "eng,finance"
// would print as two groups.
//
// Spec: §7.7 (Printed identity)
func printableGroup(g string) string {
	if strings.ContainsRune(g, ',') {
		return quoteClaim(g)
	}
	return printableClaim(g)
}

// quoteClaim writes v as the double-quoted form printableClaim describes.
func quoteClaim(v string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(v); {
		r, size := utf8.DecodeRuneInString(v[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, v[i])
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == ' ' || !claimRuneForcesQuote(r):
			b.WriteRune(r)
		case !strconv.IsPrint(r):
			// QuoteRune writes the Go escape of r between single quotes.
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		case r <= 0xFFFF:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
		i += size
	}
	b.WriteByte('"')
	return b.String()
}

// claimPrintsAsIs reports whether printableClaim returns v unchanged: v is
// valid UTF-8, its first rune is not a combining mark (category M), which
// would combine with the "=" or "," printed before it, and it holds no rune
// claimRuneForcesQuote lists.
func claimPrintsAsIs(v string) bool {
	if !utf8.ValidString(v) {
		return false
	}
	if first, _ := utf8.DecodeRuneInString(v); unicode.Is(unicode.M, first) {
		return false
	}
	return strings.IndexFunc(v, claimRuneForcesQuote) < 0
}

// claimRuneForcesQuote reports whether r makes a printed sub or email
// quoted: the ASCII space, the double quote, the backslash, a rune outside
// the general categories L, M, N, P, and S (control, format, separator,
// space, private-use, and unassigned), a rune with the property
// Other_Default_Ignorable_Code_Point (such as U+034F and the Hangul fillers
// U+115F, U+1160, U+3164, and U+FFA0) or Variation_Selector (such as U+FE0F
// and U+E0100), and U+2800 BRAILLE PATTERN BLANK.
//
// Spec: §7.7 (Printed identity)
func claimRuneForcesQuote(r rune) bool {
	switch r {
	case ' ', '"', '\\', '\u2800':
		return true
	}
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S) ||
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) ||
		unicode.Is(unicode.Variation_Selector, r)
}

// logoutCmd removes the cached tokens for the resolved registry from the
// keychain. No remote revocation is performed; the IdP retains authority
// over token lifecycle. The registry resolves from --registry, then
// PODIUM_REGISTRY, then the merged sync.yaml, mirroring `podium login` so a
// bare `podium logout` works after `podium init`. spec: §7.7.
//
//	podium logout [--registry URL]
func logoutCmd(args []string) int {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	setUsage(fs, "Remove the cached token for the resolved registry.")
	registry := fs.String("registry", "", "registry URL (resolved from the merged config when unset)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	reg, err := resolveClientRegistry(*registry)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	store := identity.KeychainStore{Service: envDefault("PODIUM_TOKEN_KEYCHAIN_NAME", "podium")}
	if err := store.Delete(reg); err != nil {
		fmt.Fprintf(os.Stderr, "delete token: %v\n", err)
		return 1
	}
	_ = store.Delete(identity.RefreshLabel(reg))
	fmt.Fprintln(os.Stderr, "Logout successful.")
	return 0
}

// guessTokenURL synthesizes a token URL from a device-auth URL when
// --token-url isn't supplied. Most IdPs expose `/token` next to
// `/device`.
func guessTokenURL(deviceURL string) string {
	for _, suffix := range []string{"/device", "/oauth2/device", "/v1/oauth/device"} {
		if len(deviceURL) > len(suffix) && deviceURL[len(deviceURL)-len(suffix):] == suffix {
			return deviceURL[:len(deviceURL)-len(suffix)] + replaceSuffix(suffix, "/device", "/token")
		}
	}
	return deviceURL + "/token"
}

func replaceSuffix(s, oldSuffix, newSuffix string) string {
	if len(s) >= len(oldSuffix) && s[len(s)-len(oldSuffix):] == oldSuffix {
		return s[:len(s)-len(oldSuffix)] + newSuffix
	}
	return s
}

func splitOn(s string) []string {
	out := []string{}
	cur := ""
	for _, r := range s {
		if r == ' ' || r == ',' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func envDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// lastPollNote names the last answer of the identity provider when the login
// deadline passed while it answered that it was unavailable, such as with a
// 5xx, which Poll polls through. A deadline reached while the identity
// provider waited for the user needs no note.
func lastPollNote(err error) string {
	var deadline *identity.PollDeadlineError
	if !errors.As(err, &deadline) || deadline.Last == nil ||
		errors.Is(deadline.Last, identity.ErrAuthorizationPending) || errors.Is(deadline.Last, identity.ErrSlowDown) {
		return ""
	}
	return fmt.Sprintf("; the identity provider last answered: %v", deadline.Last)
}
