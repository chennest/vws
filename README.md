# vws — Vaultwarden secrets for local commands

[English](README.md) | [简体中文](README.zh-CN.md)

A minimal, self-hosted "bws for Vaultwarden": fetch secrets from your
Bitwarden/Vaultwarden vault and inject them as environment variables into
local commands at run time. AI agents and scripts never see plaintext on
disk or in their context. Single Go binary, zero runtime dependencies.

## Why

Bitwarden's official Secrets Manager (`bws`) is a paid, closed-source
service. [Vaultwarden](https://github.com/dani-garcia/vaultwarden) — the
self-hosted Bitwarden-compatible server — will never support its API (the
maintainers have said so outright: licensing + a completely different
access model). `vws` gives you the `bws` workflow — machine-friendly
auth, `run`-style env injection, no plaintext on disk — on top of the
vault you already run.

## Design

- **Auth** — Bitwarden OAuth2 client credentials (generate an API key in
  the web vault under Settings → Security → API Key). Tokens refresh
  automatically on 401. The client secret, tokens, and the decrypted user
  key live in the **OS keyring** (Windows Credential Manager / Keychain /
  Secret Service); the on-disk vault cache stays encrypted.
- **Crypto** — the standard Bitwarden chain: PBKDF2/Argon2id KDF
  (salt = email; Argon2 pre-hashes the password with SHA-256) →
  HKDF-Expand("enc"/"mac") stretch → AES-256-CBC + HMAC-SHA256 for
  `2.<iv>|<ct>|<mac>` protected strings. MAC mismatch = hard reject.
- **run injection** — the child environment is stripped of all `VWS_*`
  variables first, then the selected item's `USERNAME / PASSWORD / URI /
  NOTES / TOTP` and custom fields are added as `<NAME>_*`.

## Usage

```bash
vws login   --server https://vault.example.com --client-id user.xxxx   # secret is prompted
vws unlock                                                            # master password → keys to keyring
vws sync                                                              # refresh vault cache

vws list                                    # list item names
vws get "GitHub" --field password           # print one value
vws run "GitHub" --info                     # preview variable names (no values)
vws run "GitHub" -- python demo.py          # inject GITHUB_USERNAME etc., then run
vws lock / vws logout
```

Flags may appear before or after positional arguments.

### Multi-account items

Several items can share one name (same site, different accounts). Select one
with an inline `name:username` selector or `--username`; inject both at once
and the variables carry the username in the prefix:

```bash
vws get "newapi.example.com:read_user" --field password
vws run "newapi.example.com" --username read_user -- python x.py
vws run "newapi.example.com:admin" "newapi.example.com:read_user" -- python x.py
# → NEWAPI_EXAMPLE_COM_ADMIN_PASSWORD, NEWAPI_EXAMPLE_COM_READ_USER_PASSWORD, ...
```

## Skill distribution

Install a skill (a directory with `SKILL.md`) into every agent ecosystem
you use, from one source:

```bash
vws skill add ~/my-skill                     # all agents, global scope
vws skill add ~/my-skill --target claude,codex --scope project
vws skill update --name my-skill             # re-sync from the recorded source
vws skill remove my-skill / vws skill list
```

| target  | global              | project (cwd)  |
|---------|---------------------|----------------|
| claude  | `~/.claude/skills/` | `.claude/skills/` |
| codex   | `~/.codex/skills/`  | `.codex/skills/`  |
| agents  | `~/.agents/skills/` | `.agents/skills/` |

## Install & upgrade

```bash
go build -ldflags "-s -w" -o vws . && vws install   # ~/.local/bin on every platform
vws upgrade                                          # latest GitHub Release (sha256-verified)
vws upgrade --version v0.2.2
```

- `install` copies the binary to `~/.local/bin` (Windows: also writes the
  user PATH via the registry — no `setx` truncation; POSIX: prints the rc
  line to add).
- `upgrade` downloads the matching platform artifact, verifies it against
  `checksums.txt`, replaces itself in place, and refreshes the installed
  copy. Old files are kept as `.old` and cleaned on the next upgrade.
- Releases: pushing a `v*` tag builds five platform artifacts via GitHub
  Actions (windows-amd64, linux-amd64/arm64, darwin-amd64/arm64).

## Known limitations

- Organization (org) items need the RSA org-key chain — not supported;
  marked in `list`.
- Import-damaged vault items are skipped with a warning rather than
  aborting the whole command.
- Read-only: no create/update of vault items.
- KDF parameters come from local config, falling back to
  `/identity/accounts/prelogin`.

## Build & test

```bash
go vet ./... && go test ./...
go build -ldflags "-s -w" -o vws .
```

Dependencies: `golang.org/x/crypto`, `golang.org/x/term`,
`zalando/go-keyring`, `golang.org/x/sys`.
Reference implementation: [haydonryan/vaultwarden-cli](https://github.com/haydonryan/vaultwarden-cli) (Rust — the logic blueprint).
