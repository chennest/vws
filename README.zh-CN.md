# vws — Vaultwarden secrets for local commands

[English](README.md) | [简体中文](README.zh-CN.md) | [MIT + NO CLAUDE (MITNC-1.0)](LICENSE)

`vws` 从 Bitwarden/Vaultwarden 密码库取秘钥，在运行时注入到命令的环境变量里，
脚本和 AI agent 都不需要把明文放进上下文或落到磁盘。Go 单二进制，零运行时依赖。

它是官方付费 `bws` 的自托管替代：Vaultwarden 官方明确不会实现 Secrets Manager
API（授权问题 + 访问模型不同），所以 `vws` 在你已有的密码库之上重建这套工作流——
API Key 认证、`run` 式注入、磁盘无明文。

> **怎么读这份文档。** 第 1–4 步把一台空机器带到「命令能带库里的秘钥跑起来」，
> 第 5 步是持续维护，第 6 步是参考手册。每一步都以一条验证命令收尾，agent 可以
> 严格按 1–4 步执行，在第一个校验失败处停下。

## 1. 下载安装

### 1.1 直接用 release 二进制（无需 Go 工具链）

从最新 release 取对应平台产物，先用 `checksums.txt` 校验，再执行它的 `install`
子命令。产物名带平台后缀，`install` 会统一改名成 `vws`（Windows 为 `vws.exe`），
不需要手动重命名。

压缩包里是平铺结构，且附带了这几份 README 的副本，所以要解压到独立目录——
在仓库或当前目录就地解压会把 README 覆盖掉。

```bash
# Linux / macOS
mkdir -p vws-dist && cd vws-dist
gh release download -R chennest/vws -p "vws-linux-amd64.tar.gz" -p checksums.txt
sha256sum -c checksums.txt --ignore-missing
tar xzf vws-linux-amd64.tar.gz
./vws-linux-amd64 install         # → ~/.local/bin/vws
```

```powershell
# Windows（PowerShell）—— 执行前先比对 checksums.txt 里的 sha256
New-Item -ItemType Directory -Force vws-dist | Out-Null
gh release download -R chennest/vws -p "vws-windows-amd64.zip" -p checksums.txt -D vws-dist
(Select-String -Path vws-dist\checksums.txt -Pattern 'windows-amd64').Line
Get-FileHash vws-dist\vws-windows-amd64.zip -Algorithm SHA256   # 两个哈希必须一致
Expand-Archive vws-dist\vws-windows-amd64.zip -DestinationPath vws-dist
.\vws-dist\vws-windows-amd64.exe install   # → %USERPROFILE%\.local\bin\vws.exe
```

产物清单：`vws-windows-amd64.zip`、`vws-linux-amd64.tar.gz`、
`vws-linux-arm64.tar.gz`、`vws-darwin-amd64.tar.gz`、`vws-darwin-arm64.tar.gz`
（外加 `checksums.txt`）。仓库是公开的，也可以直接从 Releases 页面匿名下载
（或 `curl -LO https://github.com/chennest/vws/releases/latest/download/<产物名>`），
`gh` 只是顺手。

### 1.2 从源码构建

```bash
go build -ldflags "-s -w" -o vws . && vws install
```

### 1.3 `install` 具体做什么

- 把当前运行中的二进制拷到 `~/.local/bin`，文件名统一成规范名 `vws`
  （Windows 为 `vws.exe`）——所以 release 产物解压到哪都能直接执行 `install`
- Windows：把该目录写进用户 PATH 的 `HKCU\Environment`（不会像 setx 截断长 PATH）
- POSIX：只打印需要追加的 rc 配置行

### 1.4 验证

```bash
vws version      # vws X.Y.Z
```

如果提示找不到 `vws`，是 PATH 变更还没进入当前 shell，重开一个终端即可。

## 2. 装好 skill

### 2.1 release 包里没有 skill

release 压缩包只包含二进制和两份 README，**不含 `.agents/`**。所以装技能必须有一份
仓库副本作为源：

```bash
git clone https://github.com/chennest/vws.git
cd vws
```

### 2.2 安装

```bash
vws skill add .agents/skills/vws                  # 全部 target，全局
vws skill add .agents/skills/vws --target agents  # 只装某一个生态
```

| target  | 全局                | 项目级（当前目录） |
|---------|---------------------|--------------------|
| claude  | `~/.claude/skills/` | `.claude/skills/`  |
| codex   | `~/.codex/skills/`  | `.codex/skills/`   |
| agents  | `~/.agents/skills/` | `.agents/skills/`  |

默认向三个目标的全局目录安装。技能名只能是单个目录名。技能目录要包含普通文件
`SKILL.md`，`remove` 会在删除前检查它。安装和更新要求源文件与目标目录为普通文件和真实目录。

### 2.3 `add` 与 `update` 的关系

`add` 会把**源的绝对路径**记在安装目录旁边：

```jsonc
// ~/.agents/skills/vws/.vws-source.json
{
  "source": "C:\\code\\vws\\.agents\\skills\\vws",   // update 就从这个路径重拷
  "added_at": "2026-11-30T01:18:46Z",
  "target": "agents",
  "scope": "global"
}
```

`update` 只按这个记录的路径做本地拷贝，不克隆、不联网。因此仓库副本要放在长期存在的
目录：源挪走后 `update` 报 `skill source not found`，重新 `add` 一次即可。

### 2.4 验证

```bash
vws skill list      # 列出各 target/scope，vws 那行会显示 ← 源绝对路径
```

agent 生态在下次启动时加载新目录；有些实现会监听技能目录，能立即看到。

## 3. 获取密钥并登录，然后 unlock

每台机器只要两条命令：`login` 存服务地址和 API Key，`unlock` 派生库密钥。
`unlock` 自己会先 sync，并在这一步拿到作 KDF salt 的账号邮箱，所以首次不需要单独跑 `sync`。

### 3.1 生成 API Key

网页库 → 设置 → 安全 → API Key，得到一对值：

```text
client_id      user.6a1c…      # 公开标识，可以进 config
client_secret  Xk3f…           # 等价于密码，按密码对待
```

### 3.2 `login`

```bash
vws login --server https://vault.example.com --client-id user.6a1c…
# Client secret: <粘贴，不回显>
# Logged in. Tokens stored in OS keyring. Next: vws unlock
```

交互登录会隐藏输入。脚本可以用 `vws login --client-secret-stdin` 从标准输入读一行，
这会优先使用传入的新密钥。HTTP 服务端需要显式加 `--allow-insecure-http`，选择会记入配置。
客户端会拒绝跨主机跳转和 HTTPS 降级。

从 v0.3.3 及更早版本升级后，请先执行一次 `vws login` 并重新输入 client secret，再执行
`vws unlock`。登录会复用原来的服务器地址和 client ID，把新凭据绑定到该账号。

### 3.3 `unlock`

```bash
vws unlock
# Master password: <粘贴，不回显>
# Vault unlocked for 15m0s.
```

默认解锁 15 分钟，从解锁成功时起算。用 `vws unlock --ttl 1h` 可以改为一小时。
脚本可以用 `vws unlock --password-stdin` 从管道读取主密码。

`unlock` 会拉取库、记下账号邮箱，并且每次都从服务端重新取 KDF 参数——网页端改过
KDF 或邮箱也不会被本地旧参数卡死。

### 3.4 验证

```bash
vws list        # 每行一个条目名
```

如果输出 `vault locked`，说明用户密钥还不在 keyring 里——`login` 和 `sync` 都不做解密，
只有 `unlock` 会。

### 3.5 很久没用之后

缓存的 access token 过期后，`sync` 和 `unlock` 会自己续期，先试
refresh token，再用已存的 `client_id` + `client_secret` 重新换：

```bash
vws sync
# Synced <N> items (<N> personal, <M> organization — org items need org keys, not yet supported).
```

不带参数的 `vws login` 也可以：直接复用已存的服务地址、client id 和 secret。只有网页端
轮换过 API Key 时才会让你输新 secret（脚本用 `--client-secret-stdin`）。

### 3.6 重新上锁

`vws lock` 只删派生出的用户密钥，API Key 和缓存 token 都保留，下次 `unlock` 只需要
主密码。`vws logout` 则清掉所有 vws 凭据、`config.json` 和同步缓存，回到 3.1
（需要重新带 `--server` / `--client-id` 登录）。

## 4. 给进程注入环境变量

### 4.1 先预览

```bash
vws run "GitHub" --info
```

只打印将被注入的变量名、不打印值——接脚本前用它确认命名。

### 4.2 执行

```bash
vws run "GitHub" -- python deploy.py
vws run "GitHub" "Cloudflare" -- ./run.sh --verbose
```

`--` 之后原样执行；`vws` 把条目字段放进子进程环境后等待其结束。子进程环境处理：

- 先剥离继承来的所有 `VWS_*` 变量（不分大小写），外层 `vws run` 的东西不会漏进来
- 再追加所选条目的字段

### 4.3 变量命名

规则：转大写，保留 `A–Z`/`0–9`，其余每个字符都变成一个 `_`（一个字符换一个，不合并）。

```text
条目 "cloud.example.com"                     → CLOUD_EXAMPLE_COM_*
  username        → CLOUD_EXAMPLE_COM_USERNAME
  password        → CLOUD_EXAMPLE_COM_PASSWORD
  uri             → CLOUD_EXAMPLE_COM_URI
  totp            → CLOUD_EXAMPLE_COM_TOTP
  notes           → CLOUD_EXAMPLE_COM_NOTES
  custom "api-key"→ CLOUD_EXAMPLE_COM_API_KEY
```

两个要留意的后果：

- **空字段会被跳过**——条目里备注留空，就完全不生成 `_NOTES` 变量，而不是生成空值
- **真冲突直接失败**——两个所选条目归一化到同一变量名且值不同时，`run` 拒绝执行：
  `environment variable collision(s) after normalization: … — refusing to silently
  overwrite a secret; use distinct item names`

### 4.4 同站多账号

同名条目可以有多个（同网站不同账号）。用内联选择器选一个，或同时注入两个、让用户名
成为变量前缀：

```bash
vws get "newapi.example.com:read_user" --field password
vws run "newapi.example.com" --username read_user -- python x.py
vws run "newapi.example.com:admin" "newapi.example.com:read_user" -- python x.py
# → NEWAPI_EXAMPLE_COM_ADMIN_PASSWORD、NEWAPI_EXAMPLE_COM_READ_USER_PASSWORD ……
```

选择器解析顺序：整串先按字面条目名精确匹配（所以含冒号的 URL 型名字不会被拆），
不命中才按末冒号拆成 `名字:用户名`，最后用 `--username` 兜底。

### 4.5 取单值

```bash
vws get "GitHub" --field password          # 默认字段
vws get "GitHub" --field totp
vws get "GitHub" --field "api-key"         # 自定义字段名
```

`--field` 可选 `password`（默认）、`username`、`uri`、`notes`、`totp` 或自定义字段名。

### 4.6 安全纪律

- 交给 agent 的永远是**条目名**，不是值：`vws run` 让明文不进对话记录
- 准备跑不可信代码前先 `vws lock`——解锁期间，同 OS 用户的任何进程都能从 keyring 读到密钥
- `client_secret` 一旦泄露：网页库吊销该 API Key、重新生成，再 `vws logout && vws login --server … --client-id …`

## 5. 更新流程

### 5.1 应用（CLI）

```bash
vws upgrade                    # 升到最新 release，sha256 校验
vws upgrade --version vX.Y.Z   # 固定版本
vws upgrade --force            # 即使目标版本相同也重新安装
vws upgrade --token-stdin      # 可选，从标准输入读取 GitHub token
```

目标版本与当前版本相同时，命令直接退出。`--force` 可与 `--version` 一起使用。
所有安装都需要通过 `checksums.txt` 中对应平台压缩包的 SHA256 校验。
校验通过后，程序原地替换自身，并刷新 `~/.local/bin`
里的安装副本。Windows 下运行中的旧文件会保留为 `.old`，下次升级自动清理。

### 5.2 skill

`vws upgrade` **不会**动已安装的技能副本——那一步独立，因为副本来自你的仓库副本，
而不是 release：

```bash
cd <仓库目录> && git pull
vws skill update --name vws
```

### 5.3 改并发布技能

- 本地闭环：改 `SKILL.md` → `vws skill update --name vws`
- 分发：提交、推送，按你的发版方式打 tag；其他机器
  `git pull && vws skill update --name vws`

### 5.4 维护 release 时

push `v*` tag → GitHub Actions 跑 vet/test/build → 五个平台产物加 `checksums.txt`
挂到 release → 各机器执行 `vws upgrade`。

## 6. 命令介绍

| 命令 | 作用 | 需要先解锁 |
|------|------|-----------|
| `vws login` | 存服务地址 + API Key；不带参数则复用已存的 | 否 |
| `vws sync` | 刷新加密的库缓存；token 过期会自动续期 | 否 |
| `vws unlock` | 先 sync，再由主密码派生用户密钥并存入 keyring | 否 |
| `vws lock` | 删掉派生出的用户密钥 | — |
| `vws logout` | 清空所有 keyring 条目、`config.json` 与 sync 缓存 | — |
| `vws list` | 列出条目名 | 是 |
| `vws get` | 打印某个条目的某个字段 | 是 |
| `vws run` | 带着条目字段作环境变量执行命令 | 是 |
| `vws skill add/update/remove/list` | 向各 agent 生态分发技能 | 否 |
| `vws install` | 把二进制拷到 `~/.local/bin` 并配好 PATH | 否 |
| `vws upgrade` | 从 GitHub Release 自升级 | 否 |
| `vws version` | 打印版本 | 否 |

### 6.1 参数

| 命令 | 参数 | 默认 | 含义 |
|------|------|------|------|
| `login` | `--server` | 已存配置 | Vaultwarden 地址，`https://…` |
| | `--client-id` | 已存配置 | API Key 的 client id（`user.…`）；换 `--server` 时必填 |
| | `--client-secret-stdin` | `false` | 从标准输入读取新的 client secret |
| | `--allow-insecure-http` | `false` | 允许明文 `http://` 服务端 |
| `unlock` | `--password-stdin` | `false` | 从管道读取主密码 |
| | `--ttl` | `15m` | 解锁有效期，支持正的时长，如 `30m`、`1h` |
| `get` | `--field` | `password` | `password`/`username`/`uri`/`notes`/`totp`/自定义字段 |
| | `--username` | — | 同名条目多账号时指定账号 |
| `run` | `--info` | `false` | 只打印变量名后退出，不打印值 |
| | `--username` | — | 同名条目多账号时指定账号 |
| `skill …` | `--target` | `all` | `claude,codex,agents,all`（逗号分隔） |
| | `--scope` | `global` | `global,project`（逗号分隔） |
| | `--name` | 取自 `SKILL.md` / 目录名 | 技能名 |
| `upgrade` | `--version` | 最新 | 目标 tag，`vX.Y.Z` |
| | `--force` | `false` | 允许重新安装当前版本 |
| | `--token-stdin` | `false` | 从标准输入读取 GitHub token，优先于环境变量和 gh |
| `install` | `--dir` | `~/.local/bin` | 安装目录 |

flag 位置随意，条目名前后均可；`--` 之后的参数原样传给子命令。不带参数执行 `vws` 会打印用法摘要。

### 6.2 状态模型

| 状态 | keyring 里的 `vws:user_key` | 可用能力 |
|------|---------------------------|---------|
| 从未登录 | 无 | 全不可用，从 3.1 开始 |
| 已登录未解锁 | 无 | `sync` 可用，`list` 报 `vault locked` |
| 已解锁 | 有 | `list`/`get`/`run` |
| 执行 `vws lock` | 已删 | 回到锁定态，API Key 与 token 保留 |
| 执行 `vws logout` | 已删 | 全部清空，回到 3.1 |
| `login` 换了 server 或 client id | 已删 | 旧账号的密钥、邮箱、KDF、缓存自动清掉，需重新 `unlock` |

### 6.3 常见报错

| 报错 | 原因 |
|------|------|
| `vault locked; run 'vws unlock' first` | 已登录但没有用户密钥——见 3.3 |
| `not logged in; run 'vws login' first` | 没有 config（从未登录或已 logout）——见 3.2 |
| `--server and --client-id are required` | 本机首次登录必须带参数；之后裸 `vws login` 即可 |
| `--client-id is required when switching --server` | 换服务器时不会把旧服的 client id 发给新服 |
| `saved client secret was rejected; …` | 网页端轮换了 API Key，重新输入或用 `--client-secret-stdin` |
| `auto re-login with saved API key failed` | token 过期且已存 API Key 也被拒——重新 `vws login` |
| `read … from keyring: …` | OS keyring 本身故障（没启 Secret Service、Keychain 锁定），不是登录过期 |
| `refusing redirect to insecure URL` / `refusing cross-host redirect` | 服务端或反代把请求跳到 `http://` 或别的域名 |
| `decrypt user key (wrong password? KDF mismatch?)` | 主密码错（KDF 参数每次 unlock 都会从服务端重取） |
| `environment variable collision(s) after normalization` | 两个条目归一化到同一变量名 |
| `skill source not found` | `.vws-source.json` 记录的源目录已不存在 |

## 设计

- **认证**：Bitwarden OAuth2 client credentials（网页库 设置 → 安全 → API Key 生成），
  401 时自动续期：先试 refresh token，再用已存 API Key 重新换 token；client secret /
  tokens / 解密后的用户密钥全部存 **OS keyring**（Windows 凭据管理器 / macOS Keychain /
  Linux Secret Service），磁盘上只有加密的 vault 缓存和非敏感 config。
- **传输**：除非 login 时加了 `--allow-insecure-http`，只走 `https://`；跳转到 `http://` 或
  别的域名一律拒绝，bearer token 和 client secret 不会被带走；遵守 `HTTPS_PROXY`。
- **加密**：标准 Bitwarden 密钥链——PBKDF2/Argon2id KDF（salt=email，Argon2 先 SHA-256
  预哈希密码）→ HKDF-Expand("enc"/"mac") stretch → AES-256-CBC + HMAC-SHA256 解密
  `2.<iv>|<ct>|<mac>`，MAC 校验失败即拒绝。
- **run 注入**：子进程环境先剥离所有 `VWS_*` 变量，再叠加所选条目的字段（`<NAME>_*`）。
- **解锁有效期**从解锁起固定计时，读取条目不会延长时限。后台计时进程到期时清理
  keyring 中的用户密钥，命令每次读取密钥也会检查期限。若计时进程因关机等原因中断，
  过期记录可能保留到下一次读取。解锁期间，同一系统用户的进程仍可访问 keyring。
  执行 `vws lock` 可立即清除用户密钥。

## 已知限制

- 组织（org）条目需要 RSA 组织密钥链，暂不支持，`list` 中会标注。
- 导入损坏的条目会跳过并告警，不会中断整条命令。
- 只读：无创建/修改条目能力。
- KDF 参数每次 `unlock` 都从 `/identity/accounts/prelogin` 重取，`config.json` 里的只是备用。

## 构建与测试

```bash
go vet ./... && go test ./...
go build -ldflags "-s -w" -o vws .
```

依赖：`golang.org/x/crypto`、`golang.org/x/term`、`zalando/go-keyring`、`golang.org/x/sys`。
参考实现：[haydonryan/vaultwarden-cli](https://github.com/haydonryan/vaultwarden-cli)（Rust，逻辑蓝本）。
