# vws — Vaultwarden secrets for local commands

一个极简的「Vaultwarden 版 bws」：把库里的秘钥在运行时注入子进程环境变量，
AI / 脚本上下文永远见不到明文落盘。Go 实现，单二进制，零运行时依赖。

## 设计

- **认证**：Bitwarden OAuth2 client credentials（网页库 Settings → Security → API Key 生成），
  token 自动刷新；client secret / tokens / 解密后的用户密钥全部存 **OS keyring**
  （Windows 凭据管理器），磁盘上只有加密的 vault 缓存和非敏感 config。
- **加密**：标准 Bitwarden 密钥链——PBKDF2/Argon2id KDF（salt=email，Argon2 先 SHA-256
  预哈希密码）→ HKDF-Expand("enc"/"mac") stretch → AES-256-CBC + HMAC-SHA256 解密
  `2.<iv>.<ct>.<mac>`，MAC 校验失败即拒绝。
- **run 注入**：子进程环境剥离所有 `VWS_*` 变量，只叠加所选条目的
  `<NAME>_USERNAME / _PASSWORD / _URI / _NOTES / _TOTP` 与自定义字段。

## 用法

```bash
vws login   --server https://vault.example.com --client-id user.xxxx   # secret 会提示输入
vws unlock                                                            # 输主密码，派生密钥存 keyring
vws sync                                                              # 拉取/刷新库缓存
vws list                                                              # 列出条目
vws get "GitHub" --field password                                     # 取单个值
vws run "GitHub" -- python demo.py                                    # 注入 GITHUB_USERNAME 等
vws lock / vws logout
```

## 已知限制（MVP）

- 组织（org）条目需要 RSA 组织密钥链，暂不支持，`list` 中会标注。
- KDF 参数优先取 config，缺失时走 `/identity/accounts/prelogin`。
- 无写入/创建条目能力（只读）。

## 构建

```bash
go build -ldflags "-s -w" -o vws.exe .
go test ./...
```

依赖仅 `golang.org/x/crypto`、`golang.org/x/term`、`zalando/go-keyring`。
参考实现：haydonryan/vaultwarden-cli（Rust，逻辑蓝本）。
