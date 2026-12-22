---
name: vws
description: 使用 vws（Vaultwarden secrets CLI）把个人 Bitwarden/Vaultwarden 密码库中的秘钥在运行时注入命令环境变量，AI 上下文与磁盘全程无明文。当用户提到 vws、给 AI/脚本喂 API key 或密码、vws run/get/list/unlock、密码库秘钥注入环境变量、skill 分发/同步到 Claude/Codex/agents、或从 Vaultwarden 取秘钥跑命令时使用。含认证流程、命令用法、skill 子命令、已知坑与安全纪律。
---

# vws 使用说明

`vws` 是 Go 单二进制工具（**mini bws for Vaultwarden**）：从个人 Vaultwarden 密码库取秘钥，
运行时注入子进程环境变量；同时内置 `skill` 子命令把技能文件分发到各 agent 生态。
定位对齐官方付费的 Bitwarden Secrets Manager（`bws`），但服务端是自托管的 Vaultwarden，免费。

- **仓库**：`https://github.com/chennest/vws`（公开仓库，本文件即仓库内 `.agents/skills/vws/SKILL.md`）
- **已安装副本**：`~/.local/bin/vws(.exe)`——三平台统一安装位（`vws install` 装的，upgrade 会自动同步刷新它）
- **依赖**：Go 1.26+（国内网络可设 `GOPROXY=https://goproxy.cn,direct`；GOSUMDB 用 `sum.golang.org` 走代理，勿用 sum.golang.google.cn）

## 架构与安全模型

| 层 | 做法 |
|---|---|
| 认证 | Bitwarden OAuth2 client credentials（网页库 设置→安全→API Key 生成）；token 过期（401）时先试 refresh token，再用已存的 client_id + client_secret 自动重新换 token，**不需要重新 login** |
| 密钥链 | PBKDF2/Argon2id KDF（salt=email，Argon2 先 SHA-256 预哈希密码）→ HKDF-Expand("enc"/"mac") stretch → AES-256-CBC + HMAC-SHA256 解密 `2.<iv>\|<ct>\|<mac>` |
| 存储 | client secret / tokens / 解密后用户密钥 → **OS keyring**（Windows 凭据管理器 / macOS Keychain / Linux Secret Service）；磁盘只有非敏感 config.json + 加密态 sync 缓存（Windows 在 `%APPDATA%\vws\`） |
| 网络 | 拒绝 https→http 降级跳转和跨域跳转（防止 token / secret 被带到明文或别的主机）；http:// 服务端必须 `login --allow-insecure-http` 显式允许，并记进 config；遵守 `HTTPS_PROXY` |
| run 注入 | 子进程环境先剥离所有 `VWS_*` 变量（不分大小写）再叠加所选条目字段；变量名冲突直接拒绝；同名多账号可用 `名字:用户名` 选择或同时注入（变量带用户名前缀） |

## 秘钥命令速查

```powershell
# 一次性初始化（已配置过则跳过）
vws login --server https://vault.example.com --client-id user.xxxx   # secret 会提示输入
vws unlock                                                           # 终端隐藏输入主密码，自动 sync，默认解锁 15 分钟
vws unlock --ttl 1h                                                  # 本次解锁一小时

# 之后很久没用也不用重配：token 过期 sync/unlock 会自动用已存 API key 续期
vws sync                                    # 刷新库缓存
vws login                                   # 不带参数 = 用已存的 server / client-id / secret 重新登录（API key 被轮换过才会提示输入新 secret）

# 日常使用
vws list                                    # 列出全部条目名
vws get "条目名" --field username           # 取单值（password/username/uri/notes/totp/自定义字段名）
vws get "api.example.com:read_user" --field password   # 多账号：名字:用户名 内联选择
vws get "http://h:5174:admin" --field password         # URL 型条目名：按最后一个冒号拆用户名
# 选择器解析顺序：整串先按字面名精确匹配（URL 名含冒号不会被拆）→ 不命中才按 名字:用户名 拆（末冒号）→ --username 兜底
vws run "条目名" --info                     # 按注入顺序预览会注入哪些变量名（不吐值）
vws run "条目名" -- python demo.py          # 注入 <NAME>_USERNAME/_PASSWORD/_URI/自定义字段 后执行
vws run "站点:admin" "站点:reader" -- cmd   # 同站双账号同时注入：变量自动带用户名前缀 SITE_ADMIN_* / SITE_READER_*
vws lock / vws logout                       # 锁定 / 清除全部本地状态（logout 连 config 一起清，之后要带参数重新 login）
```

- flag 位置随意：`vws get "X" --field uri` 与 `vws get --field uri "X"` 等价；`--` 之后的参数原样交给子命令
- 环境变量命名：条目名与字段名转大写、只保留 `[A-Z0-9]`，其余**每个字符各换一个** `_`（不合并），如 `cloud.example.com` → `CLOUD_EXAMPLE_COM_PASSWORD`，自定义字段 `api-key` → `CLOUD_EXAMPLE_COM_API_KEY`
- 空字段不生成变量：条目备注留空就没有 `_NOTES`，而不是给空值
- 两个条目归一化到同一变量名且值不同时直接失败（`environment variable collision(s) after normalization`），不会静默覆盖某个秘钥
- 脚本通过管道配合 `vws login --client-secret-stdin`、`vws unlock --password-stdin` 或 `vws upgrade --token-stdin` 传入一行密钥。交互时直接使用隐藏输入。
- 从 v0.3.3 及更早版本升级后，执行一次 `vws login` 并重新输入 client secret，再执行 `vws unlock`，服务器和 client ID 可复用。

## skill 分发命令

把一个技能（含 `SKILL.md` 的目录）安装/同步到各 agent 的技能目录，一份源多处生效：

```powershell
vws skill add .agents/skills/vws                    # 默认：全部 agent + 全局
vws skill add ~/my-skill --target claude,codex       # 指定 agent
vws skill add ~/my-skill --scope project             # 装到当前目录项目级
vws skill add ~/my-skill --target agents --scope global,project

vws skill update --name vws                         # 按 add 时记录的源路径重新同步
vws skill remove vws --target codex                 # 从指定位置卸载
vws skill list                                       # 列出各 agent 各 scope 已装的技能
```

| target | 全局 | 项目级（当前目录） |
|---|---|---|
| `claude` | `~/.claude/skills/` | `.claude/skills/` |
| `codex` | `~/.codex/skills/` | `.codex/skills/` |
| `agents`（通用） | `~/.agents/skills/` | `.agents/skills/` |

- 默认 `--target all`（三个都装）、`--scope global`
- 安装时会写入 `.vws-source.json` 记录源路径，`update` 靠它增量重同步；源目录里的旧 manifest 不会被拷贝
- **标准工作流**：改仓库里的 `.agents/skills/vws/SKILL.md` → `vws skill update --name vws`（按 `.vws-source.json` 记录的源路径重拷，等价于再 `add` 一次覆盖）→ `git push`
- **注意两件事**：release 产物里不含 `.agents/`，装技能必须有一份仓库副本；`vws upgrade` 不会更新已安装的技能副本，技能更新是独立一步

## 安装与自升级

```powershell
# 新机器：clone 后编译安装，或从 release 取产物（解压到临时目录后执行它自己的 install，产物名会被统一改成 vws）
go build -ldflags "-s -w" -o vws.exe .
vws install                 # 装到 ~/.local/bin（三平台统一）；Windows 自动写用户 PATH，POSIX 打印 rc 配置行

vws upgrade                 # 升到最新 GitHub Release（公开仓库匿名即可；有 GITHUB_TOKEN / gh 登录会自动带上，免匿名限流）
vws upgrade --version vX.Y.Z  # 升到指定版本
vws upgrade --force           # 同版本默认跳过，加此参数可以重装，仍须校验 SHA256
```

- 下载对应平台产物 → sha256 校验（checksums.txt）→ 原地替换当前二进制，**并自动同步刷新 `~/.local/bin` 安装副本**；Windows 下旧文件存为 `.old`，下次升级自动清理
- **发版流程**：改代码 → `git push`（CI 跑 vet/test/build）→ `git tag vX.Y.Z && git push --tags` → Release 工作流构建五平台产物（windows/linux×2/darwin×2）+ checksums + GitHub Release → 各机器 `vws upgrade`

## 已知坑

1. **保护字符串分隔符是 `|` 不是 `.`**：Bitwarden 格式为 `2.<iv>|<ct>|<mac>`（版本号后一个点，三段之间竖线）。写错会报 `malformed type-2 protected string`。
2. **导入损坏条目**：历史导入可能产生损坏条目（解密报 mac mismatch），`list/get/run` 会跳过并告警，不影响其余条目。条数随库变化，别写死具体数字。
3. **组织（org）条目不支持**：需要 RSA 组织密钥链，未实现，list 中标注 `[org — unsupported]`。
4. **KDF 参数**：每次 `unlock` 都向 `/identity/accounts/prelogin` 取最新参数（Vaultwarden 返回 `kdf`/`kdfIterations` 字段名），网页端改过 KDF 或邮箱也不会卡死；prelogin 失败才回退本地缓存。
5. **HKDF 用标准库**：Go 1.24+ 的 `crypto/hkdf`（`hkdf.Expand(sha256.New, prk, string(info), length)`，泛型 API），勿手写。
6. **unlock 卡 mac mismatch ≠ 工具 bug**：先用官方 `bw unlock --passwordenv BW_PASSWORD --raw` 交叉验证；再不行上服务器比对 `password_hash`（`docker cp` 出 db.sqlite3 后用 python `hashlib.pbkdf2_hmac` 两层派生比对，算完必须删掉临时 db 副本）。

## 状态模型（判断当前能做什么）

看 keyring 里有没有 `vws:user_key`，而不是看「有没有 login」：

| 状态 | keyring 中的 `vws:user_key` | 可用能力 |
|---|---|---|
| 从未登录 | 无 | 全部不可用，从带参数的 `login` 开始 |
| 已登录未解锁 | 无 | `sync` 可用；`list` 报 `vault locked; run 'vws unlock' first` |
| 已解锁 | 有 | `list` / `get` / `run` |
| `vws lock` | 已删 | 回到锁定态，API Key 与 token 保留 |
| `vws logout` | 已删 | 清理 vws 的凭据、config.json 和同步缓存，回到带参数的 `login` |
| `login` 换了 server 或 client-id | 已删 | 旧账号的用户密钥、邮箱、KDF、缓存自动清掉，需重新 `unlock` |

解锁默认有效期为 15 分钟，读条目不会续期。后台计时进程到期清理 keyring 中的用户密钥，每次取密钥也会检查期限。计时进程中断时，过期记录可能保留到下次读取。解锁期间同一 OS 用户的其他进程也能读取 keyring，跑不可信代码前先执行 `vws lock`。

## 常见报错对照

| 报错 | 原因与处置 |
|---|---|
| `vault locked; run 'vws unlock' first` | 已登录但无用户密钥，需要 `unlock`（不是没登录） |
| `not logged in; run 'vws login' first` | 没有 config（从未登录或已 logout），带 `--server --client-id` 登录 |
| `--server and --client-id are required` | 本机没有已存配置时首次 login 必须带参数；已登录过的话裸 `vws login` 即可 |
| `--client-id is required when switching --server` | 换服务器时不会把旧服的 client_id 带过去，显式指定 |
| `saved client secret was rejected; ...` | 网页端轮换过 API Key，交互终端会提示输入新 secret，脚本用 `--client-secret-stdin` |
| `auto re-login with saved API key failed` | token 过期且已存 API key 也被拒，按上一条重新 `vws login` |
| `read ... from keyring: ...` | OS keyring 本身故障（Linux 未启 Secret Service、Keychain 锁定等），不是登录过期 |
| `refusing redirect to insecure URL` / `refusing cross-host redirect` | 服务端（或反代）把请求跳到 http 或别的域名，修反代配置 |
| `decrypt user key (wrong password? KDF mismatch?)` | 主密码错（KDF 每次都会从服务端刷新，见坑 6） |
| `environment variable collision(s) after normalization` | 两个条目归一化到同一变量名且值不同，改名再注入 |
| `skill source not found` | `.vws-source.json` 记录的源目录已不存在，重新 `skill add` |

## 重新编译

```powershell
go vet ./... ; go test ./...
go build -ldflags "-s -w" -o vws.exe .
```

## 安全纪律

- **主密码只在终端输**（`vws unlock` 隐藏输入），永远不要贴进聊天/issue/代码
- client_secret 同理；一旦泄露（出现在任何对话记录里），立即去网页库重新生成 API Key + 改主密码，然后 `vws logout && vws login --server ... --client-id ...` 重配
- 给 AI 用秘钥的标准姿势就是 `vws run`：AI 上下文里只有条目名和变量名，永远看不到值
- 浏览器自动填充的密码**不等于**用户记得的密码——密码错先查浏览器密码管理器
