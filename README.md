# vws — Vaultwarden secrets for local commands

[English](README.md) | [简体中文](README.zh-CN.md) | [MIT + NO CLAUDE (MITNC-1.0)](LICENSE)

`vws` fetches secrets from your Bitwarden/Vaultwarden vault and injects them as
environment variables into a command at run time, so scripts and AI agents never
need the plaintext in their context or on disk. Single Go binary, zero runtime
dependencies.

It is a self-hosted stand-in for Bitwarden's paid `bws`: Vaultwarden will never
implement the Secrets Manager API (licensing + a different access model), so
`vws` rebuilds that workflow — API-key auth, `run`-style injection, no plaintext
at rest — on top of the vault you already run.

> **How to read this.** Steps 1–4 take a bare machine to a process running with
> vault secrets in its environment. Step 5 keeps things current, step 6 is the
> reference. Every step ends with a verification command, so an agent can follow
> 1–4 literally and stop at the first failing check.

## 1. Install

### 1.1 Prebuilt binary (no Go toolchain)

Take the asset for your platform from the latest release, verify it against
`checksums.txt`, then run its `install` subcommand. The artifact name carries the
platform; `install` renames it to `vws` (`vws.exe` on Windows), so no manual
rename is needed.

The archive is flat and also bundles a copy of these README files, so extract it
into a dedicated directory — unpacking in place would overwrite them.

```bash
# Linux / macOS
mkdir -p vws-dist && cd vws-dist
gh release download -R chennest/vws -p "vws-linux-amd64.tar.gz" -p checksums.txt
sha256sum -c checksums.txt --ignore-missing
tar xzf vws-linux-amd64.tar.gz
./vws-linux-amd64 install         # → ~/.local/bin/vws
```

```powershell
# Windows (PowerShell) — verify the hash against checksums.txt before running
New-Item -ItemType Directory -Force vws-dist | Out-Null
gh release download -R chennest/vws -p "vws-windows-amd64.zip" -p checksums.txt -D vws-dist
(Select-String -Path vws-dist\checksums.txt -Pattern 'windows-amd64').Line
Get-FileHash vws-dist\vws-windows-amd64.zip -Algorithm SHA256   # hashes must match
Expand-Archive vws-dist\vws-windows-amd64.zip -DestinationPath vws-dist
.\vws-dist\vws-windows-amd64.exe install   # → %USERPROFILE%\.local\bin\vws.exe
```

Assets: `vws-windows-amd64.zip`, `vws-linux-amd64.tar.gz`,
`vws-linux-arm64.tar.gz`, `vws-darwin-amd64.tar.gz`,
`vws-darwin-arm64.tar.gz` (plus `checksums.txt`). The repository is public, so
the assets can also be fetched anonymously from the Releases page (or with
`curl -LO https://github.com/chennest/vws/releases/latest/download/<asset>`);
`gh` is only a convenience.

### 1.2 From source

```bash
go build -ldflags "-s -w" -o vws . && vws install
```

### 1.3 What `install` does

- copies the running binary to `~/.local/bin` under the canonical name `vws`
  (`vws.exe` on Windows) — which is why a release artifact can be run from
  wherever it was extracted
- Windows: writes the user PATH into `HKCU\Environment` (no `setx` truncation)
- POSIX: only prints the rc line to add

### 1.4 Verify

```bash
vws version      # vws X.Y.Z
```

If `vws` is not found, the PATH change has not reached the current shell yet —
open a new terminal.

## 2. Install the agent skill

### 2.1 The release archive does not contain the skill

A release archive bundles only the binary and the two READMEs; `.agents/` is not
in it. Installing the skill therefore needs a checkout to copy from:

```bash
git clone https://github.com/chennest/vws.git
cd vws
```

### 2.2 Add it

```bash
vws skill add .agents/skills/vws                  # every target, global scope
vws skill add .agents/skills/vws --target agents  # one ecosystem only
```

| target  | global              | project (cwd)  |
|---------|---------------------|----------------|
| claude  | `~/.claude/skills/` | `.claude/skills/` |
| codex   | `~/.codex/skills/`  | `.codex/skills/`  |
| agents  | `~/.agents/skills/` | `.agents/skills/` |

By default, vws installs to all three global skill directories. Use a single
directory name for the skill. Add and update require regular source files and
real destination directories. Removal checks for a regular `SKILL.md` first.

### 2.3 How `add` and `update` relate

`add` records the **absolute path of the source** next to the installed copy:

```jsonc
// ~/.agents/skills/vws/.vws-source.json
{
  "source": "C:\\code\\vws\\.agents\\skills\\vws",   // update re-copies from here
  "added_at": "2026-11-30T01:18:46Z",
  "target": "agents",
  "scope": "global"
}
```

`update` copies from that recorded path — it never clones or fetches. So the
checkout must live somewhere durable: if the source moves, `update` fails with
`skill source not found` and re-running `add` is the fix.

### 2.4 Verify

```bash
vws skill list      # lists each target/scope and, for vws, ← <abs source path>
```

An agent ecosystem picks the new directory up on its next start; some watch the
skills directory and see it live.

## 3. Connect the vault: API key → login → unlock

Two commands, once per machine: `login` stores the server and API key,
`unlock` derives the vault key. `unlock` syncs on its own — that is where it
learns the account email used as the KDF salt — so no separate `sync` is needed
the first time.

### 3.1 Create an API key

Web vault → Settings → Security → API Key. It yields a pair:

```text
client_id      user.6a1c…      # public identifier, safe to store in config
client_secret  Xk3f…           # password-equivalent; treat like a password
```

### 3.2 `login`

```bash
vws login --server https://vault.example.com --client-id user.6a1c…
# Client secret: <paste — not echoed>
# Logged in. Tokens stored in OS keyring. Next: vws unlock
```

The interactive prompt hides the secret. For automation, use
`vws login --client-secret-stdin` to read a new secret from a pipe and replace
the saved value. Plain HTTP requires `--allow-insecure-http`. The client
remembers this choice and rejects cross-host redirects and HTTPS downgrades.

After upgrading from v0.3.3 or earlier, run `vws login` once to bind fresh
credentials to the saved server and client ID. Enter the client secret at the
prompt, then run `vws unlock`.

### 3.3 `unlock`

```bash
vws unlock
# Master password: <paste — not echoed>
# Vault unlocked for 15m0s.
```

Each unlock refreshes the vault, email address and KDF parameters. The default
unlock lasts 15 minutes. Use `vws unlock --ttl 1h` for one hour or
`vws unlock --password-stdin` to read a master password from a pipe.

### 3.4 Verify

```bash
vws list        # item names, one per line
```

If this prints `vault locked`, the user key is not in the keyring — `login` and
`sync` do not decrypt anything, only `unlock` does.

### 3.5 Coming back after a long break

When the cached access token expires, `sync`
and `unlock` renew it on their own — first with the refresh token, then with the
saved `client_id` + `client_secret`:

```bash
vws sync
# Synced <N> items (<N> personal, <M> organization — org items need org keys, not yet supported).
```

A bare `vws login` (no flags) also works: it reuses the saved server, client id,
and secret. Only if the API key was rotated in the web vault does it ask for the
new secret. Scripts can use `--client-secret-stdin`.

### 3.6 Locking again

`vws lock` drops only the derived user key: the API key and cached tokens stay,
so the next unlock needs the master password and nothing else. `vws logout`
wipes vws credentials, `config.json` and the sync cache, taking you
back to step 3.1 (with `--server` / `--client-id` again).

## 4. Inject secrets into a process

### 4.1 Preview first

```bash
vws run "GitHub" --info
```

Prints the variable names that would be injected, without values — the right way
to confirm naming before wiring a script.

### 4.2 Run

```bash
vws run "GitHub" -- python deploy.py
vws run "GitHub" "Cloudflare" -- ./run.sh --verbose
```

Everything after `--` is executed verbatim; `vws` puts the item's fields into the
child environment and waits for it. Child environment handling:

- every inherited `VWS_*` variable (any letter case) is stripped first, so
  nothing from an outer `vws run` leaks inward
- the selected items' fields are appended after that

### 4.3 Variable naming

The rule is: uppercase, keep `A–Z`/`0–9`, and every other character becomes one
`_` (one per character, no collapsing).

```text
item "cloud.example.com"                     → CLOUD_EXAMPLE_COM_*
  username        → CLOUD_EXAMPLE_COM_USERNAME
  password        → CLOUD_EXAMPLE_COM_PASSWORD
  uri             → CLOUD_EXAMPLE_COM_URI
  totp            → CLOUD_EXAMPLE_COM_TOTP
  notes           → CLOUD_EXAMPLE_COM_NOTES
  custom "api-key"→ CLOUD_EXAMPLE_COM_API_KEY
```

Two consequences worth knowing:

- **empty fields are skipped** — a blank note produces no `_NOTES` variable at
  all, rather than an empty one
- **a real collision is fatal** — if two selected items normalize to the same
  variable name with different values, `run` refuses:
  `environment variable collision(s) after normalization: … — refusing to
  silently overwrite a secret; use distinct item names`

### 4.4 Multi-account items

Several items can share a name (one site, several accounts). Select one inline,
or inject both at once and let the username become part of the prefix:

```bash
vws get "newapi.example.com:read_user" --field password
vws run "newapi.example.com" --username read_user -- python x.py
vws run "newapi.example.com:admin" "newapi.example.com:read_user" -- python x.py
# → NEWAPI_EXAMPLE_COM_ADMIN_PASSWORD, NEWAPI_EXAMPLE_COM_READ_USER_PASSWORD, …
```

Selector resolution order: the whole string is matched as a literal item name
first (so a URL-style name containing a colon is not split), then `name:username`
on the last colon, then `--username` as the fallback.

### 4.5 One-off values

```bash
vws get "GitHub" --field password          # default field
vws get "GitHub" --field totp
vws get "GitHub" --field "api-key"         # custom field name
```

`--field` accepts `password` (default), `username`, `uri`, `notes`, `totp`, or a
custom field name.

### 4.6 Safety rules

- hand an agent the **item name**, never the value: `vws run` keeps plaintext out
  of the transcript
- `vws lock` before running code you do not trust — while unlocked, any process
  running as your OS user can read the key from the keyring
- a leaked `client_secret` means: revoke the API key in the web vault, generate a
  new one, then `vws logout && vws login --server … --client-id …` again

## 5. Updating

### 5.1 The CLI

```bash
vws upgrade                    # latest release, sha256-verified
vws upgrade --version vX.Y.Z   # pin a version
vws upgrade --force            # reinstall even when the versions match
vws upgrade --token-stdin      # optional GitHub token from stdin
```

If the target version is already installed, the command exits. You can combine
`--force` with `--version`. Every install requires a matching SHA256 entry in
`checksums.txt`. After verification, vws replaces itself and refreshes the
`~/.local/bin` copy. Windows may retain a running executable as `.old`
until the next upgrade.

### 5.2 The skill

`vws upgrade` does **not** touch installed skill copies — that is a separate
step, because the copy comes from your checkout, not from the release:

```bash
cd <checkout> && git pull
vws skill update --name vws
```

### 5.3 Editing and shipping a skill change

- local loop: edit `SKILL.md` → `vws skill update --name vws`
- shipping: commit, push, and bump whatever tag your release process uses; other
  machines pick it up with `git pull && vws skill update --name vws`

### 5.4 If you maintain the releases

Push `v*` tag → GitHub Actions runs vet/test/build → five platform artifacts plus
`checksums.txt` are attached to the release → consumers run `vws upgrade`.

## 6. Command reference

| command | what it does | needs vault unlocked |
|---------|--------------|----------------------|
| `vws login` | store server URL + API key; bare `vws login` reuses the saved ones | no |
| `vws sync` | refresh the encrypted vault cache; renews an expired token by itself | no |
| `vws unlock` | sync, then derive the user key from the master password into the keyring | no |
| `vws lock` | drop the derived user key | — |
| `vws logout` | wipe every keyring entry, `config.json`, and the sync cache | — |
| `vws list` | list item names | yes |
| `vws get` | print one field of one item | yes |
| `vws run` | run a command with an item's fields as environment variables | yes |
| `vws skill add/update/remove/list` | distribute skills to agent ecosystems | no |
| `vws install` | copy the binary to `~/.local/bin` and wire PATH | no |
| `vws upgrade` | self-upgrade from GitHub Releases | no |
| `vws version` | print the version | no |

### 6.1 Flags

| command | flag | default | meaning |
|---------|------|---------|---------|
| `login` | `--server` | saved config | Vaultwarden URL, `https://…` |
| | `--client-id` | saved config | API key client id (`user.…`); required when switching `--server` |
| | `--client-secret-stdin` | `false` | read a new client secret from stdin |
| | `--allow-insecure-http` | `false` | permit a plain `http://` server |
| `unlock` | `--password-stdin` | `false` | read the master password from a pipe |
| | `--ttl` | `15m` | positive unlock lifetime such as `30m` or `1h` |
| `get` | `--field` | `password` | `password`/`username`/`uri`/`notes`/`totp`/custom field |
| | `--username` | — | pick an account when several items share a name |
| `run` | `--info` | `false` | print variable names and exit, no values |
| | `--username` | — | pick an account when several items share a name |
| `skill …` | `--target` | `all` | `claude,codex,agents,all` (comma-separated) |
| | `--scope` | `global` | `global,project` (comma-separated) |
| | `--name` | from `SKILL.md` / dir name | skill name |
| `upgrade` | `--version` | latest | target tag, `vX.Y.Z` |
| | `--force` | `false` | allow reinstalling the current version |
| | `--token-stdin` | `false` | read a GitHub token from stdin before checking the environment or gh |
| `install` | `--dir` | `~/.local/bin` | install directory |

Flags may appear before or after positional arguments; everything after `--` is
passed through untouched. Running `vws` with no arguments prints the usage
summary.

### 6.2 State model

| state | `vws:user_key` in keyring | what works |
|-------|---------------------------|------------|
| never logged in | absent | nothing; start at step 3.1 |
| logged in, never unlocked | absent | `sync`, `list` fails with `vault locked` |
| unlocked | present | `list`/`get`/`run` |
| `vws lock` | deleted | back to locked; API key and tokens kept |
| `vws logout` | deleted | everything gone, back to step 3.1 |
| `login` with another server / client id | deleted | previous account's key, email, KDF, and cache cleared; `unlock` again |

### 6.3 Errors worth knowing

| message | cause |
|---------|-------|
| `vault locked; run 'vws unlock' first` | logged in but no user key — step 3.3 |
| `not logged in; run 'vws login' first` | no config (never logged in, or after `logout`) — step 3.2 |
| `--server and --client-id are required` | first login on this machine; afterwards a bare `vws login` is enough |
| `--client-id is required when switching --server` | the old server's client id is never sent to a new server |
| `saved client secret was rejected; …` | enter the rotated API key or use `--client-secret-stdin` |
| `auto re-login with saved API key failed` | token expired and the saved API key was rejected too — `vws login` again |
| `read … from keyring: …` | the OS keyring itself failed (no Secret Service, locked Keychain) — not an expired login |
| `refusing redirect to insecure URL` / `refusing cross-host redirect` | the server or its reverse proxy redirects to `http://` or another host |
| `decrypt user key (wrong password? KDF mismatch?)` | wrong master password (KDF params are re-read from the server on every unlock) |
| `environment variable collision(s) after normalization` | two selected items map to one variable name |
| `skill source not found` | the directory recorded in `.vws-source.json` moved |

## Design

- **Auth** — Bitwarden OAuth2 client credentials (generate an API key in the web
  vault under Settings → Security → API Key). On a 401 the token is renewed
  automatically: refresh token first, then a fresh client-credentials grant with
  the saved API key. The client secret, tokens, and the decrypted user key live
  in the **OS keyring** (Windows Credential Manager / Keychain / Secret Service);
  the on-disk vault cache stays encrypted.
- **Transport** — `https://` only unless `--allow-insecure-http` was given at
  login; redirects to `http://` or to another host are refused so a bearer token
  or client secret is never forwarded; `HTTPS_PROXY` is honored.
- **Crypto** — the standard Bitwarden chain: PBKDF2/Argon2id KDF (salt = email;
  Argon2 pre-hashes the password with SHA-256) → HKDF-Expand("enc"/"mac")
  stretch → AES-256-CBC + HMAC-SHA256 for `2.<iv>|<ct>|<mac>` protected strings.
  MAC mismatch = hard reject.
- **run injection** — the child environment is stripped of all `VWS_*` variables
  first, then the selected items' fields are added as `<NAME>_*`.
- Each unlock sets a fixed deadline. A background timer removes the user key at
  expiry. Every key read also checks the deadline. If the timer is interrupted
  by a reboot, an expired entry can remain in the keyring until the next read.
  Processes running as the same OS user can access the keyring. Run `vws lock`
  to remove the user key immediately.

## Known limitations

- Organization (org) items need the RSA org-key chain — not supported; marked in
  `list`.
- Import-damaged vault items are skipped with a warning rather than aborting the
  whole command.
- Read-only: no create/update of vault items.
- KDF parameters are re-read from `/identity/accounts/prelogin` on every
  `unlock`; the cached copy in `config.json` is only a fallback.

## Build & test

```bash
go vet ./... && go test ./...
go build -ldflags "-s -w" -o vws .
```

Dependencies: `golang.org/x/crypto`, `golang.org/x/term`, `zalando/go-keyring`,
`golang.org/x/sys`.
Reference implementation: [haydonryan/vaultwarden-cli](https://github.com/haydonryan/vaultwarden-cli)
(Rust — the logic blueprint).
