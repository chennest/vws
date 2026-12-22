// Package cmds implements the vws subcommands.
package cmds

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/term"

	"vws/internal/api"
	"vws/internal/bwcrypto"
	"vws/internal/store"
)

const usage = `vws — Vaultwarden secrets for local commands (a mini bws for Vaultwarden)

Usage:
  vws login   [--server URL --client-id ID] [--client-secret-stdin]  store/refresh server + API key
  vws unlock  [--ttl 15m] [--password-stdin]                   temporarily unlock the vault
  vws lock                                                     forget vault keys
  vws sync                                                     refresh vault cache
  vws list                                                     list item names
  vws get NAME [--field F]                                     print a secret value
  vws run ITEM[:USERNAME]... [--username U] -- CMD ARGS...                               run with secrets in env
  vws skill add SRC [--name N] [--target claude,codex,agents|all] [--scope global,project]
                                                               install a skill to agents
  vws skill update --name N                                    re-sync from recorded source
  vws skill remove NAME / vws skill list                       manage installed skills
  vws upgrade [--version vX.Y.Z] [--force] [--token-stdin]     self-upgrade from GitHub Release
  vws install [--dir D]                                        安装到 ~/.local/bin 并配好 PATH
  vws logout                                                   wipe all stored state
  vws version

Login flow: create an API key in the web vault (Settings > Security > API Key),
then run: vws login --server https://vault.example.com --client-id user.xxxx
The client secret and tokens live in the OS keyring (Windows Credential
Manager); the vault cache on disk stays encrypted.
`

// Usage returns the top-level help text.
func Usage() string { return usage }

// Version is the tool version.
const Version = "vws 0.3.4"

// Reject legacy arguments before flag parsing so diagnostics never print a secret.
func rejectInlineSecret(args []string, name string) error {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		flagName, value, assigned := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if flagName == name || (flagName == name+"-stdin" && assigned && value != "true" && value != "false") {
			return fmt.Errorf("use --%s-stdin to supply the secret through stdin", name)
		}
	}
	return nil
}

// readHiddenInput reads a secret from the terminal without echo, or a single
// line from stdin when not attached to a TTY (e.g. pipes or Mintty).
func readHiddenInput(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// Login stores the server + OAuth2 API key and validates them.
// Omitted flags fall back to the saved config and OS keyring so a bare
// `vws login` can re-authenticate without re-entering server/API key.
func Login(args []string) error {
	if err := rejectInlineSecret(args, "client-secret"); err != nil {
		return err
	}
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	server := fs.String("server", "", "Vaultwarden server URL (https://...)")
	clientID := fs.String("client-id", "", "API key client id (user.xxxxxxxx)")
	secretStdin := fs.Bool("client-secret-stdin", false, "read a fresh client secret from stdin instead of reusing the saved secret")
	allowHTTP := fs.Bool("allow-insecure-http", false, "permit http:// server URLs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument(s), use --server / --client-id flags")
	}

	cfg, err := store.LoadConfig()
	if err != nil {
		return err
	}
	srv := strings.TrimRight(strings.TrimSpace(*server), "/")
	switchingServer := srv != "" && cfg.Server != "" && srv != cfg.Server
	if srv == "" {
		srv = cfg.Server
	}
	cid := strings.TrimSpace(*clientID)
	if cid == "" {
		if switchingServer {
			return fmt.Errorf("--client-id is required when switching --server")
		}
		cid = cfg.ClientID
	}
	if srv == "" || cid == "" {
		return fmt.Errorf("--server and --client-id are required")
	}

	var sec string
	reusedSecret := false
	sameTarget := srv == cfg.Server && cid == cfg.ClientID
	if !*secretStdin && sameTarget && cfg.LoginID != "" {
		saved, _, err := store.Credentials(cfg)
		if err != nil {
			return fmt.Errorf("read client secret from keyring: %w", err)
		}
		if saved != "" {
			sec = saved
			reusedSecret = true
		}
	}
	if sec == "" {
		var err error
		sec, err = readHiddenInput("Client secret: ")
		if err != nil {
			return fmt.Errorf("read client secret: %w", err)
		}
		if sec == "" {
			return fmt.Errorf("empty client secret")
		}
	}

	allowHTTPFlag := *allowHTTP || (*server == "" && cfg.AllowInsecureHTTP)
	c, err := api.New(srv, allowHTTPFlag)
	if err != nil {
		return err
	}
	tr, err := c.Login(cid, sec)
	if errors.Is(err, api.ErrInvalidCredentials) && reusedSecret {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return fmt.Errorf("saved client secret was rejected; use --client-secret-stdin or run in an interactive terminal")
		}
		fmt.Fprintf(os.Stderr, "vws: saved client secret was rejected; enter a new one.\n")
		sec, err = readHiddenInput("Client secret: ")
		if err != nil {
			return fmt.Errorf("read client secret: %w", err)
		}
		if sec == "" {
			return fmt.Errorf("empty client secret")
		}
		tr, err = c.Login(cid, sec)
	}
	if err != nil {
		return fmt.Errorf("login failed: %w", err)
	}
	next := store.Config{
		Server:            c.BaseURL,
		ClientID:          cid,
		AllowInsecureHTTP: allowHTTPFlag && strings.HasPrefix(c.BaseURL, "http://"),
	}
	if sameTarget {
		next.Email, next.Kdf = cfg.Email, cfg.Kdf
	}
	if err := store.CommitLogin(*cfg, next, sec, tr); err != nil {
		return err
	}
	if k, err := store.LoadUserKey(); err == nil && k != nil {
		fmt.Println("Logged in. Tokens stored in OS keyring.")
	} else {
		fmt.Println("Logged in. Tokens stored in OS keyring. Next: vws unlock")
	}
	return nil
}

// Unlock derives the user symmetric key from the master password and stores
// it in the OS keyring.
func Unlock(args []string) error {
	if err := rejectInlineSecret(args, "password"); err != nil {
		return err
	}
	fs := flag.NewFlagSet("unlock", flag.ExitOnError)
	passwordStdin := fs.Bool("password-stdin", false, "read the master password from a pipe")
	ttl := fs.Duration("ttl", 15*time.Minute, "time until the vault automatically locks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: vws unlock [--ttl 15m] [--password-stdin]")
	}
	if *ttl <= 0 {
		return fmt.Errorf("--ttl must be positive")
	}
	if *passwordStdin && term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("--password-stdin requires redirected input, use 'vws unlock' for a hidden prompt")
	}
	cfg, err := store.LoadConfig()
	if err != nil {
		return err
	}
	if cfg.Server == "" {
		return fmt.Errorf("not logged in; run 'vws login' first")
	}

	sr, err := authedSync(cfg)
	if err != nil {
		return err
	}
	// Record the account email for future unlocks.
	emailChanged := false
	if sr.Profile.Email != "" && sr.Profile.Email != cfg.Email {
		cfg.Email = sr.Profile.Email
		emailChanged = true
	}
	if cfg.Email == "" {
		return fmt.Errorf("account email missing from sync profile; cannot derive vault keys")
	}

	// Refresh KDF params from prelogin so server-side KDF upgrades or email
	// changes never trap the user with stale cached parameters.
	kdf := cfg.Kdf
	pc, err := api.New(cfg.Server, cfg.AllowInsecureHTTP)
	if err != nil {
		return err
	}
	if pr, perr := pc.Prelogin(cfg.Email); perr == nil {
		kdf = preloginKdf(pr)
		cfg.Kdf = kdf
	} else if kdf.Iterations == 0 || emailChanged {
		return fmt.Errorf("prelogin: %w", perr)
	}

	pw, err := readHiddenInput("Master password: ")
	if err != nil {
		return fmt.Errorf("read password: %w", err)
	}
	if pw == "" {
		return fmt.Errorf("empty master password")
	}

	master, err := bwcrypto.DeriveMasterKey(pw, cfg.Email, kdf)
	if err != nil {
		return err
	}
	encKey, macKey, err := bwcrypto.StretchKeys(master)
	if err != nil {
		return err
	}
	stretched := &bwcrypto.SymmetricKey{EncKey: encKey, MacKey: macKey}
	rawUserKey, err := stretched.Decrypt(sr.Profile.Key)
	if err != nil {
		return fmt.Errorf("decrypt user key (wrong password? KDF mismatch?): %w", err)
	}
	if _, err := bwcrypto.NewSymmetricKey(rawUserKey); err != nil {
		return err
	}
	if err := store.SaveSync(cfg, sr); err != nil {
		return err
	}
	if err := store.Unlock(cfg, rawUserKey, *ttl); err != nil {
		return fmt.Errorf("unlock vault: %w", err)
	}
	fmt.Printf("Vault unlocked for %s.\n", *ttl)
	return nil
}

func preloginKdf(pr *api.PreloginResponse) bwcrypto.KdfParams {
	t := pr.KdfTypeRaw
	if t == 0 && pr.KdfAlias != 0 {
		t = pr.KdfAlias
	}
	p := bwcrypto.KdfParams{Type: t, Iterations: pr.KdfIterations, MemoryMiB: 64, Parallelism: 4}
	if pr.KdfMemory != nil {
		p.MemoryMiB = *pr.KdfMemory
	}
	if pr.KdfParallelism != nil {
		p.Parallelism = *pr.KdfParallelism
	}
	if t == bwcrypto.KdfArgon2id && p.Iterations == 0 {
		p.Iterations = 3
	}
	return p
}

// Lock removes the stored user key.
func Lock() error {
	if err := store.DeleteUserKey(); err != nil {
		return err
	}
	fmt.Println("Vault locked.")
	return nil
}

// Sync refreshes the encrypted vault cache.
func Sync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: vws sync")
	}
	cfg, err := store.LoadConfig()
	if err != nil {
		return err
	}
	if cfg.Server == "" {
		return fmt.Errorf("not logged in; run 'vws login' first")
	}
	sr, err := authedSync(cfg)
	if err != nil {
		return err
	}
	if cfg.Email == "" && sr.Profile.Email != "" {
		cfg.Email = sr.Profile.Email
	}
	if err := store.SaveSync(cfg, sr); err != nil {
		return err
	}
	personal, org := 0, 0
	for _, ci := range sr.Ciphers {
		if ci.OrganizationID != "" {
			org++
		} else {
			personal++
		}
	}
	fmt.Printf("Synced %d items (%d personal, %d organization — org items need org keys, not yet supported).\n",
		len(sr.Ciphers), personal, org)
	return nil
}

// unlockedKey loads the keyring-stored user key or fails with guidance.
func unlockedKey() (*bwcrypto.SymmetricKey, error) {
	k, err := store.LoadUserKey()
	if err != nil {
		return nil, err
	}
	if k == nil {
		return nil, fmt.Errorf("vault locked; run 'vws unlock' first")
	}
	return k, nil
}

type plainItem struct {
	Name     string
	Username string
	Password string
	URI      string
	TOTP     string
	Notes    string
	Fields   []struct{ Name, Value string }
	IsOrg    bool
}

func decryptVault(key *bwcrypto.SymmetricKey) ([]plainItem, error) {
	sr, err := store.LoadSyncCache()
	if err != nil {
		return nil, err
	}
	return decryptCiphers(key, sr.Ciphers), nil
}

func decryptCiphers(key *bwcrypto.SymmetricKey, ciphers []api.Cipher) []plainItem {
	var items []plainItem
	skipped := 0
	for _, ci := range ciphers {
		it := plainItem{IsOrg: ci.OrganizationID != ""}
		if it.IsOrg {
			// Org items use per-org keys we don't have (RSA chain); keep the
			// name for listing but no values.
			it.Name = "<org item " + ci.ID + ">"
			items = append(items, it)
			continue
		}
		itemKey := key
		if ci.Key != "" {
			rawItemKey, err := key.Decrypt(ci.Key)
			if err != nil {
				skipped++
				fmt.Fprintf(os.Stderr, "vws: skipping undecryptable item %s (cipher key: %v)\n", ci.ID, err)
				continue
			}
			itemKey, err = bwcrypto.NewSymmetricKey(rawItemKey)
			if err != nil {
				skipped++
				fmt.Fprintf(os.Stderr, "vws: skipping undecryptable item %s (cipher key: %v)\n", ci.ID, err)
				continue
			}
		}
		var err error
		if it.Name, err = itemKey.DecryptString(ci.Name); err != nil {
			// Undecryptable items are usually import-damaged vault entries;
			// skip them rather than aborting the whole listing.
			skipped++
			fmt.Fprintf(os.Stderr, "vws: skipping undecryptable item %s (%v)\n", ci.ID, err)
			continue
		}
		if ci.Login != nil {
			// Damaged subfields degrade to empty rather than aborting.
			it.Username, _ = itemKey.DecryptString(ci.Login.Username)
			it.Password, _ = itemKey.DecryptString(ci.Login.Password)
			if len(ci.Login.Uris) > 0 {
				it.URI, _ = itemKey.DecryptString(ci.Login.Uris[0].Uri)
			}
			it.TOTP = ci.Login.TOTP
		}
		it.Notes, _ = itemKey.DecryptString(ci.Notes)
		for _, f := range ci.Fields {
			fn, errName := itemKey.DecryptString(f.Name)
			fv, _ := itemKey.DecryptString(f.Value)
			if errName != nil || fn == "" {
				continue
			}
			it.Fields = append(it.Fields, struct{ Name, Value string }{fn, fv})
		}
		items = append(items, it)
	}
	if skipped > 0 {
		fmt.Fprintf(os.Stderr, "vws: %d undecryptable item(s) skipped (likely import-damaged)\n", skipped)
	}
	return items
}

// List prints all decryptable item names.
func List(args []string) error {
	_ = args
	key, err := unlockedKey()
	if err != nil {
		return err
	}
	items, err := decryptVault(key)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.IsOrg {
			fmt.Printf("  %s  [org — unsupported]\n", it.Name)
			continue
		}
		u := it.Username
		if u == "" {
			u = "—"
		}
		fmt.Printf("  %-40s %s\n", it.Name, u)
	}
	if len(items) == 0 {
		fmt.Println("(vault is empty)")
	}
	return nil
}

// reorderFlags moves dash-prefixed args (and their values, for flags listed
// in valueFlags) to the front so Go's flag package sees them even when
// written after positional arguments. A bare "--" stays where it is.
func reorderFlags(args []string, valueFlags map[string]bool) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i:]...)
			break
		}
		if len(a) > 1 && strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if idx := strings.IndexByte(name, '='); idx >= 0 {
				continue // --flag=value already self-contained
			}
			if valueFlags[name] && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, a)
	}
	return append(flags, positional...)
}

// Get prints one field of a named item.
func Get(args []string) error {
	fs := flag.NewFlagSet("get", flag.ExitOnError)
	field := fs.String("field", "password", "field: password|username|uri|notes|totp or a custom field name")
	user := fs.String("username", "", "pick this account when several items share one name")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"field": true, "username": true})); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: vws get NAME [--field F] [--username U]")
	}
	key, err := unlockedKey()
	if err != nil {
		return err
	}
	items, err := decryptVault(key)
	if err != nil {
		return err
	}
	it, err := selectItem(items, fs.Arg(0), *user)
	if err != nil {
		return err
	}
	switch strings.ToLower(*field) {
	case "password":
		fmt.Println(it.Password)
	case "username":
		fmt.Println(it.Username)
	case "uri":
		fmt.Println(it.URI)
	case "notes":
		fmt.Println(it.Notes)
	case "totp":
		fmt.Println(it.TOTP)
	default:
		for _, f := range it.Fields {
			if strings.EqualFold(f.Name, *field) {
				fmt.Println(f.Value)
				return nil
			}
		}
		return fmt.Errorf("item %q has no field %q", it.Name, *field)
	}
	return nil
}

func findItems(items []plainItem, name string) []plainItem {
	var out []plainItem
	for _, it := range items {
		if !it.IsOrg && strings.EqualFold(it.Name, name) {
			out = append(out, it)
		}
	}
	return out
}

// selectItem resolves one item by (name, username). Same-site
// multi-account vaults legitimately contain several items with one name;
// --username picks between them instead of failing.
// parseSelector splits an inline "name:username" selector at the LAST
// colon: item names are often URLs ("http://host:port") that contain
// colons themselves, and literal-first matching has already had its chance.
func parseSelector(sel string) (name, username string) {
	if i := strings.LastIndexByte(sel, ':'); i >= 0 {
		return sel[:i], sel[i+1:]
	}
	return sel, ""
}

// filterByUser narrows a candidate list to items whose username matches
// (case-insensitive). Returns nil when nothing matches.
func filterByUser(cands []plainItem, user string) []plainItem {
	var filtered []plainItem
	for _, m := range cands {
		if strings.EqualFold(m.Username, user) {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

// selectItem resolves one vault item from a selector. Resolution order:
//
//  1. Literal match: any item whose name equals the WHOLE selector —
//     vault items are frequently named after URLs ("http://host:port"),
//     so a literal hit means the string is a name and it is never split.
//     Multiple literal hits (multi-account) narrow via fallbackUser.
//  2. Inline selector: "name:username" when no item carries the literal name.
//  3. fallbackUser (--username) applies when the selector has no inline part.
//
// Ambiguity (several items sharing the name) is an error listing the
// candidate usernames — never a silent guess.
func selectItem(items []plainItem, sel, fallbackUser string) (*plainItem, error) {
	if literal := findItems(items, sel); len(literal) > 0 {
		if fallbackUser != "" {
			if filtered := filterByUser(literal, fallbackUser); len(filtered) == 1 {
				return &filtered[0], nil
			} else if len(filtered) == 0 {
				return nil, fmt.Errorf("no item %q with username %q", sel, fallbackUser)
			}
		}
		if len(literal) == 1 {
			return &literal[0], nil
		}
		return nil, ambiguityError(literal, sel)
	}
	name, user := parseSelector(sel)
	if user == "" {
		user = fallbackUser
	}
	matches := findItems(items, name)
	if len(matches) == 0 {
		return nil, fmt.Errorf("no item named %q", name)
	}
	if len(matches) == 1 {
		if user != "" && !strings.EqualFold(matches[0].Username, user) {
			return nil, fmt.Errorf("item %q has username %q, not %q", name, matches[0].Username, user)
		}
		return &matches[0], nil
	}
	if user != "" {
		if filtered := filterByUser(matches, user); len(filtered) == 1 {
			return &filtered[0], nil
		} else if len(filtered) == 0 {
			return nil, fmt.Errorf("no item %q with username %q", name, user)
		}
	}
	return nil, ambiguityError(matches, name)
}

// ambiguityError lists the distinct usernames of the candidates so the user
// can pick one with --username or an inline selector.
func ambiguityError(cands []plainItem, name string) error {
	var users []string
	seenUser := map[string]bool{}
	for _, m := range cands {
		u := m.Username
		if u == "" {
			u = "(no username)"
		}
		if !seenUser[strings.ToLower(u)] {
			seenUser[strings.ToLower(u)] = true
			users = append(users, u)
		}
	}
	return fmt.Errorf("ambiguous name %q matches %d items (usernames: %s); use --username to select one", name, len(cands), strings.Join(users, ", "))
}

func envName(prefix, field string) string {
	norm := func(s string) string {
		var b strings.Builder
		for _, r := range strings.ToUpper(s) {
			switch {
			case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
				b.WriteRune(r)
			default:
				b.WriteByte('_')
			}
		}
		return b.String()
	}
	if prefix == "" {
		return norm(field)
	}
	return norm(prefix) + "_" + norm(field)
}

// Run executes a command with the named items' secrets injected as
// environment variables. All VWS_* variables are stripped from the child
// environment first so nothing vws-related leaks downward.
func Run(args []string) error {
	// Split at the "--" separator first: only the item-selection part may
	// have its flags reordered; the command after "--" is untouchable.
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	var head, tail []string
	if sep < 0 {
		head = args
	} else {
		head, tail = args[:sep], args[sep+1:]
	}
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	infoOnly := fs.Bool("info", false, "print the variables that would be injected and exit")
	user := fs.String("username", "", "pick this account when several items share one name")
	if err := fs.Parse(reorderFlags(head, map[string]bool{"username": true})); err != nil {
		return err
	}
	rest := append(append([]string{}, fs.Args()...), tail...)
	names, command := rest, tail
	if sep >= 0 {
		names = fs.Args()
		command = tail
	}
	if len(names) == 0 {
		return fmt.Errorf("no items selected; name at least one vault item before --")
	}

	key, err := unlockedKey()
	if err != nil {
		return err
	}
	items, err := decryptVault(key)
	if err != nil {
		return err
	}

	// Resolve every selection first: inline "name:username" selectors win
	// over the global --username, which applies to plain names only.
	type chosenItem struct {
		item   plainItem
		prefix string
	}
	var chosen []chosenItem
	prefixCount := map[string]int{}
	seenSel := map[string]bool{}
	for _, n := range names {
		it, err := selectItem(items, n, *user)
		if err != nil {
			return err
		}
		// The same account selected twice ("x:a" "x:a", or "x" "x:a") is
		// one injection, not two — otherwise the prefix would wrongly
		// switch to the username-suffixed form.
		dedupe := strings.ToLower(it.Name) + "\x00" + strings.ToLower(it.Username)
		if seenSel[dedupe] {
			continue
		}
		seenSel[dedupe] = true
		chosen = append(chosen, chosenItem{item: *it, prefix: it.Name})
		prefixCount[it.Name]++
	}
	// Same-name multi-account injection: when one name is selected several
	// times (different accounts), fold the username into the env prefix
	// instead of silently overwriting — SITE_ADMIN_PASSWORD /
	// SITE_READER_PASSWORD rather than one winner.
	for i := range chosen {
		if prefixCount[chosen[i].prefix] > 1 && chosen[i].item.Username != "" {
			chosen[i].prefix = chosen[i].item.Name + "_" + chosen[i].item.Username
		}
	}

	envVars := map[string]string{}
	var order []string
	var collisions []string
	add := func(k, v string) {
		if v == "" {
			return
		}
		if prev, exists := envVars[k]; exists {
			if prev != v {
				collisions = append(collisions, k)
			}
			return
		}
		envVars[k] = v
		order = append(order, k)
	}
	for _, ch := range chosen {
		it, p := ch.item, ch.prefix
		add(envName(p, "username"), it.Username)
		add(envName(p, "password"), it.Password)
		add(envName(p, "uri"), it.URI)
		add(envName(p, "totp"), it.TOTP)
		add(envName(p, "notes"), it.Notes)
		for _, f := range it.Fields {
			add(envName(p, f.Name), f.Value)
		}
	}
	if len(collisions) > 0 {
		return fmt.Errorf("environment variable collision(s) after normalization: %s — refusing to silently overwrite a secret; use distinct item names", strings.Join(collisions, ", "))
	}

	if *infoOnly {
		fmt.Println("Environment variables that would be injected:")
		for _, k := range order {
			fmt.Println("  " + k)
		}
		return nil
	}
	if len(command) == 0 {
		return fmt.Errorf("no command given after --")
	}

	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	for _, kv := range os.Environ() {
		if len(kv) >= 4 && strings.EqualFold(kv[:4], "VWS_") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	for k, v := range envVars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		return err
	}
	return nil
}

// Logout wipes all stored state.
func Logout() error {
	if err := store.Wipe(); err != nil {
		return err
	}
	fmt.Println("Logged out; tokens, secrets and keyring entries removed.")
	return nil
}

// authedSync runs sync with automatic token refresh / client-credentials
// re-login on 401 (or when no access token is cached yet).
func authedSync(cfg *store.Config) (*api.SyncResponse, error) {
	c, err := api.New(cfg.Server, cfg.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	sec, t, err := store.Credentials(cfg)
	if err != nil {
		return nil, err
	}
	if t != nil && t.AccessToken != "" {
		c.Token = t.AccessToken
		sr, err := c.Sync()
		if err == nil {
			return sr, nil
		}
		if err != api.ErrUnauthorized {
			return nil, err
		}
	}
	tr, err := renewTokenWith(c, cfg.ClientID, t, sec)
	if err != nil {
		return nil, err
	}
	if err := store.SaveTokens(cfg, tr); err != nil {
		return nil, fmt.Errorf("store tokens in keyring: %w", err)
	}
	c.Token = tr.AccessToken
	return c.Sync()
}

func renewTokenWith(c *api.Client, clientID string, t *store.Tokens, clientSecret string) (*api.TokenResponse, error) {
	var refreshErr error
	if t != nil && t.RefreshToken != "" {
		tr, err := c.Refresh(t.RefreshToken)
		if err == nil {
			return tr, nil
		}
		refreshErr = err
	}
	if clientID != "" && clientSecret != "" {
		tr, err := c.Login(clientID, clientSecret)
		if err == nil {
			return tr, nil
		}
		return nil, fmt.Errorf("auto re-login with saved API key failed: %w (run 'vws login')", err)
	}
	if refreshErr != nil {
		return nil, fmt.Errorf("refresh token failed: %w (run 'vws login')", refreshErr)
	}
	return nil, fmt.Errorf("session expired and no saved API key to refresh; run 'vws login'")
}
