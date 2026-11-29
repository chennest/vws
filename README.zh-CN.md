# vws — Vaultwarden secrets for local commands

[English](README.md) | [简体中文](README.zh-CN.md)

一个极简的自托管「bws for Vaultwarden」：从 Bitwarden/Vaultwarden 密码库取秘钥，
在运行时注入本地命令的环境变量。AI 与脚本上下文永远见不到明文落盘。
Go 单二进制，零运行时依赖。

## 为什么做

官方 Bitwarden Secrets Manager（`bws`）是付费闭源服务，而
[Vaultwarden](https://github.com/dani-garcia/vaultwarden)（自托管 Bitwarden 兼容服务端）
官方明确表示永远不会支持它的 API（授权问题 + 访问模型完全不同）。
`vws` 在你已有的密码库之上，给你 `bws` 的工作流——机器友好认证、
`run` 式环境变量注入、磁盘无明文。

## 设计

- **认证**：Bitwarden OAuth2 client credentials（网页库 设置 → 安全 → API Key 生成），
  token 401 自动刷新；client secret / tokens / 解密后的用户密钥全部存 **OS keyring**
  （Windows 凭据管理器 / macOS Keychain / Linux Secret Service），磁盘上只有加密的
  vault 缓存和非敏感 config。
- **加密**：标准 Bitwarden 密钥链——PBKDF2/Argon2id KDF（salt=email，Argon2 先 SHA-256
  预哈希密码）→ HKDF-Expand("enc"/"mac") stretch → AES-256-CBC + HMAC-SHA256 解密
  `2.<iv>|<ct>|<mac>`，MAC 校验失败即拒绝。
- **run 注入**：子进程环境先剥离所有 `VWS_*` 变量，再叠加所选条目的
  `USERNAME / PASSWORD / URI / NOTES / TOTP` 与自定义字段（`<NAME>_*`）。

## 用法

```bash
vws login   --server https://vault.example.com --client-id user.xxxx   # secret 会提示输入
vws unlock                                                            # 输主密码，派生密钥存 keyring
vws sync                                                              # 拉取/刷新库缓存

vws list                                    # 列出条目名
vws get "GitHub" --field password           # 取单个值
vws run "GitHub" --info                     # 预览变量名（不吐值）
vws run "GitHub" -- python demo.py          # 注入 GITHUB_USERNAME 等后执行
vws lock / vws logout
```

flag 位置随意（条目名前后均可）。

### 同站多账号

同名条目可以有多个（同网站不同账号）。用内联 `名字:用户名` 选择器或 `--username` 选一个；
要同时注入两个账号，变量名会自动带上用户名前缀：

```bash
vws get "newapi.example.com:read_user" --field password
vws run "newapi.example.com" --username read_user -- python x.py
vws run "newapi.example.com:admin" "newapi.example.com:read_user" -- python x.py
# → NEWAPI_EXAMPLE_COM_ADMIN_PASSWORD、NEWAPI_EXAMPLE_COM_READ_USER_PASSWORD ……
```

## skill 分发

把一个技能（含 `SKILL.md` 的目录）从单一源安装到所有 agent 生态：

```bash
vws skill add ~/my-skill                     # 全部 agent，全局
vws skill add ~/my-skill --target claude,codex --scope project
vws skill update --name my-skill             # 按记录的源路径重同步
vws skill remove my-skill / vws skill list
```

| target  | 全局                | 项目级（当前目录） |
|---------|---------------------|--------------------|
| claude  | `~/.claude/skills/` | `.claude/skills/`  |
| codex   | `~/.codex/skills/`  | `.codex/skills/`   |
| agents  | `~/.agents/skills/` | `.agents/skills/`  |

## 安装与升级

```bash
go build -ldflags "-s -w" -o vws . && vws install   # 三平台统一 ~/.local/bin
vws upgrade                                          # 升到最新 GitHub Release（sha256 校验）
vws upgrade --version v0.2.2
```

- `install` 拷贝二进制到 `~/.local/bin`（Windows 经注册表写用户 PATH——不会像 setx
  截断长 PATH；POSIX 打印待加的 rc 配置行）
- `upgrade` 下载对应平台产物 → `checksums.txt` 校验 → 原地替换自身，并同步刷新安装副本；
  旧文件存为 `.old`，下次升级自动清理
- 发版：push `v*` tag 触发 GitHub Actions 构建五平台产物
  （windows-amd64、linux-amd64/arm64、darwin-amd64/arm64）

## 已知限制

- 组织（org）条目需要 RSA 组织密钥链，暂不支持，`list` 中会标注。
- 导入损坏的条目会跳过并告警，不会中断整条命令。
- 只读：无创建/修改条目能力。
- KDF 参数优先取本地 config，缺失时走 `/identity/accounts/prelogin`。

## 构建与测试

```bash
go vet ./... && go test ./...
go build -ldflags "-s -w" -o vws .
```

依赖：`golang.org/x/crypto`、`golang.org/x/term`、`zalando/go-keyring`、`golang.org/x/sys`。
参考实现：[haydonryan/vaultwarden-cli](https://github.com/haydonryan/vaultwarden-cli)（Rust，逻辑蓝本）。
