# xai-smart-router

CLIProxyAPI **Scheduler + Usage** 插件：解决 Grok/xAI 免费池在多会话、多账号场景下的调度失衡与 429 风暴。

| 项 | 值 |
|----|----|
| 插件 ID / 配置键 | `xai-smart-router` |
| 能力 | `scheduler` + `usage_plugin` |
| 语言 | Go（`c-shared`） |
| 版本 | `0.1.0` |
| 默认作用范围 | `provider=xai`（可配置） |
| 仓库 | https://github.com/ZC-eto/cpa-plugin-xai-smart-router |

---

## 安装方式

### 方式 A：插件商店（推荐，与 grok-panel 相同）

**1. 配置 CPA `config.yaml`**

```yaml
plugins:
  enabled: true
  dir: "plugins"
  store-sources:
    - "https://raw.githubusercontent.com/ZC-eto/cpa-plugin-xai-smart-router/main/registry.json"
  configs:
    xai-smart-router:
      enabled: true
      priority: 10
      providers:
        - xai
      strategy: spread
      ban_quota_seconds: 28800
      ban_rps_seconds: 300
      prefer_never_used: true
      log_picks: true   # 上线观察期建议开，稳定后关
```

**2. 重启 CPA**

**3. 管理中心 → 插件商店 → 安装 xAI Smart Router**

或 API：

```bash
curl -X POST \
  -H "Authorization: Bearer YOUR_MANAGEMENT_KEY" \
  "https://YOUR_CPA_HOST/v0/management/plugin-store/xai-smart-router/install?source=YOUR_SOURCE_ID&version=v0.1.0"
```

### 方式 B：手动安装

从 [Releases](https://github.com/ZC-eto/cpa-plugin-xai-smart-router/releases) 下载与宿主匹配的 zip，解压后放入：

```text
plugins/linux/amd64/xai-smart-router-v0.1.0.so
```

并写入 `plugins.configs.xai-smart-router`（见上）。

**全局只能有一个 Scheduler 插件生效**；安装时请关闭其它 `capabilities.scheduler=true` 的插件。

### 推荐宿主配置（插件外）

```yaml
routing:
  strategy: round-robin
  session-affinity: true
  session-affinity-ttl: "1h"
request-retry: 3
max-retry-credentials: 8
disable-cooling: false
```

---

## 1. 要解决什么问题

线上观测（CLIProxy + CPA Manager）里，Grok 失败的主因**不是** OIDC 文件普遍坏掉，而是：

| 根因 | 表现 |
|------|------|
| **R1 首次绑号 fill-first** | 新 session 全挤到排序最前的账号；`session-affinity` 只会粘住这个坏选择 |
| **R2 free 日额度** | `429 subscription:free-usage-exhausted`（约 2M token / 滚动 24h） |
| **R3 单 team 低 RPS** | `429 resource-exhausted`（约 2 req/s） |
| **R4 重试扫号** | 一次用户请求换多个号，面板失败次数被放大 |
| **R5 池假大** | 上千 auth 文件，真正被用的只有几十个 |
| **R6 冷却语义粗** | 额度耗尽与瞬时 RPS 需要不同禁用时长 |

本插件**不**消灭 free 额度物理上限，而是让调度行为正确：

1. **同会话粘账号**（减少会话内身份抖动 / RPS 尖刺）
2. **跨会话分散账号**（把 1000+ 号真正用起来）
3. **按失败类型分级软禁用**（额度长禁、RPS 短禁、死号长禁）
4. 与宿主自带 cooldown / retry **叠加**，不替换宿主安全网

---

## 2. 功能一览

| 功能 | 说明 |
|------|------|
| Session sticky | 从 Header/Metadata 提取 session，同 session(+model) 复用同一 auth；**不受** `recent_fail_avoid` 影响（仅 soft-ban / non-ready 会打断） |
| Spread 首次分配 | 新 session / 无 session：ready 上 RR；`prefer_never_used` 时约 **3/4 冷号探索 + 1/4 全池**，避免热号饿死 |
| 分级 soft-ban | 解析 `usage.handle` 失败 body/status，写入 `banned_until` |
| 候选过滤 | 跳过 ban 中、非 ready、provider 不匹配、近期刚失败的号 |
| 健康计数 | 每 auth 累计 success/fail/token，供 least-used 倾向与观测 |
| 状态持久化（可选） | ban + 计数落盘，进程重启不丢冷却 |
| 可配置策略 | `spread`（默认）/ `sticky_only` / `fill_first_legacy`（仅调试） |

**不做：** 改宿主全局 `request-retry`、铸造 OIDC、入口全局限流、删除 auth 文件。

---

## 3. 逻辑详解

### 3.1 请求路径

```text
客户端请求
  → 宿主准备 Candidates（可用 auth 列表）
  → scheduler.pick（本插件）
       1. 若 provider 不在作用范围 → Handled=false（回落宿主）
       2. 提取 session_id
       3. 过滤 ready 候选（skip ban / non-ready / recent-fail）
       4. sticky 命中且未 soft-ban / host 仍 ready → 返回该 AuthID（**忽略** recent_fail 窗口）
       5. 否则按 strategy 在 ready（排除 recent_fail）上选号 → 写入 session 映射 → 返回 AuthID
  → 宿主用选中 auth 调 cli-chat-proxy
  → usage.handle（本插件）
       成功：success++、token 累加；可选清除 RPS 短 ban
       失败：分类 → soft-ban → 清除相关 session 绑定
  → 宿主仍可按自身逻辑 suspend / 换号重试
       再次 pick 时插件继续避开已 ban 的号
```

### 3.2 Session 提取（与宿主 SessionAffinity 对齐）

优先级从高到低：

1. `metadata.user_id` 中 Claude Code 格式：`_session_{uuid}`
2. Header `X-Session-ID`
3. Header `Session_id` / `Session-Id`（Codex）
4. Header `X-Client-Request-Id`
5. Header / metadata `conversation_id`
6. （可选）前几条消息 hash — MVP 未实现，无以上字段时视为 **no-session**

缓存键：

```text
session_key = session_id
若 session_key_include_model=true:
  session_key = session_id + "\x00" + model
```

TTL：`session_ttl_seconds`（默认 3600）。访问命中可刷新 TTL。

### 3.3 候选过滤

对每个 candidate：

| 检查 | 条件 |
|------|------|
| Provider | 空配置=全部；否则 provider 在 `providers` 列表中（大小写不敏感） |
| Host status | `skip_non_ready=true` 时，status 空或 ready/active/available 才可进；disabled/cooldown 等跳过 |
| Soft-ban | `now < banned_until` → 跳过（**sticky 也会检查**） |
| Recent fail | 本 auth 在 `recent_fail_avoid_seconds` 内失败过 → **仅新分配/rebind 跳过**；**sticky 命中不受影响** |

若过滤后 **0 个候选**：

- 先放宽 `recent_fail` 再试一轮；仍为 0 则 `Handled=false`，让宿主内置调度兜底

### 3.4 选号策略 `strategy`

#### `spread`（默认，生产推荐）

1. Sticky 命中且未 soft-ban / host 仍 ready → 用绑定 auth（**忽略 recent_fail**）  
2. 否则新分配：  
   - `prefer_never_used=true` 且仍有冷号时：约 **3/4** 次只在冷号池 RR，**1/4** 次在全部 ready RR（避免已验证号饿死）  
   - 无冷号时：全部 ready RR  
3. RR 游标按 `provider|model|bucket` 分片（`cold` / `all` / `mix`），互不干扰  

**故意不使用 fill-first** 作为新会话默认，否则 R1 复现。

#### `sticky_only`

- 仅做 sticky  
- 未命中时 `DelegateBuiltin: round-robin`  
- 适合「最小干预、主要靠宿主 RR」的部署  

#### `fill_first_legacy`

- 未命中 sticky 时 `DelegateBuiltin: fill-first`  
- **仅用于 A/B 对比**，生产 free 池不要开  

### 3.5 失败分类与 soft-ban

输入：`usage.handle` 的 `Failed` / `Failure.StatusCode` / `Failure.Body` / `AuthID` / `Provider` / `Model`。

| 类型 | 识别启发式 | 默认时长配置键 | 默认秒 |
|------|------------|----------------|--------|
| `quota` | body 含 `free-usage-exhausted`、`subscription:free-usage`、`included free usage` 等（**不含**裸 `subscription:`） | `ban_quota_seconds` | 28800（8h） |
| `rps` | status 429 或 body 含 `resource-exhausted` / `Requests per Second` / `rate limit`，且不是 quota | `ban_rps_seconds` | 300（5min） |
| `auth_dead` | body 含 `permission-denied` / chat denied / invalid token，或 **带 body 的** 401/403 | `ban_auth_dead_seconds` | 86400（24h） |
| `other` | 其它 Failed（含空 body 的 401/403，避免误长禁可刷新 token） | `ban_other_seconds`（0=不 ban） | 0 |

规则：

- 同一 auth 再次失败：取 **更晚的** `banned_until`（不缩短已有更长 ban）  
- 成功：  
  - `success++`，累加 `Detail.TotalTokens`（或 input+output）  
  - 若 `ban_on_success_clear_rps=true` 且当前 ban reason 是 `rps` → 立即解禁  
  - **不会**因一次成功清除 `quota` / `auth_dead`  
- ban 生效时：删除所有指向该 auth 的 session 绑定，迫使后续 rebind  

> 插件 soft-ban 与宿主 `SuspendClient` / cooldown **并行**。宿主仍可能在更短窗口后把号放回 Candidates；插件会继续挡到自己的 `banned_until`。

### 3.6 与宿主配置的协作

推荐宿主侧（插件外）：

```yaml
routing:
  strategy: round-robin          # 插件 Handled=false 时的兜底；也避免其它路径 fill-first
  session-affinity: true         # 双保险；插件自己也 sticky
  session-affinity-ttl: "1h"

request-retry: 3
max-retry-credentials: 8         # 禁止 0（全池扫描会把面板失败打爆）
disable-cooling: false
```

插件 **不能**改这些值，请在部署清单里一起改。

全局只应有一个 Scheduler 插件生效；安装本插件时关闭其它 `capabilities.scheduler=true` 的插件。

---

## 4. 配置

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    xai-smart-router:
      enabled: true
      priority: 10

      # 作用 provider；空数组或省略 = 全部
      providers:
        - xai

      # spread | sticky_only | fill_first_legacy
      strategy: spread

      session_ttl_seconds: 3600
      session_key_include_model: true

      ban_quota_seconds: 28800
      ban_rps_seconds: 300
      ban_auth_dead_seconds: 86400
      ban_other_seconds: 0
      ban_on_success_clear_rps: true

      prefer_never_used: true
      skip_non_ready: true
      recent_fail_avoid_seconds: 45

      persist_state: false
      # 相对进程工作目录或绝对路径
      state_path: "plugins/xai-smart-router/state.json"

      log_picks: false
```

### 配置字段说明

| 字段 | 类型 | 默认 | 含义 |
|------|------|------|------|
| `providers` | string[] | `["xai"]` | 生效的 provider；`[]` 表示全部 |
| `strategy` | enum | `spread` | 选号策略 |
| `session_ttl_seconds` | int | `3600` | session→auth 绑定 TTL |
| `session_key_include_model` | bool | `true` | 绑定是否按 model 隔离 |
| `ban_quota_seconds` | int | `28800` | free-usage 冷却 |
| `ban_rps_seconds` | int | `300` | RPS 429 冷却 |
| `ban_auth_dead_seconds` | int | `86400` | 401/403 冷却 |
| `ban_other_seconds` | int | `0` | 其它失败冷却，0=不 ban |
| `ban_on_success_clear_rps` | bool | `true` | 成功是否解除 rps ban |
| `prefer_never_used` | bool | `true` | 优先使用从未打过的号 |
| `skip_non_ready` | bool | `true` | 跳过宿主非 ready 状态 |
| `recent_fail_avoid_seconds` | int | `45` | 刚失败的号短暂避开 |
| `persist_state` | bool | `false` | 是否落盘 |
| `state_path` | string | 见上 | 状态文件路径 |
| `log_picks` | bool | `false` | 每次 pick 打 info 级日志（经 host.log，若可用则 stdout） |

热更新：宿主调用 `plugin.reconfigure` 时重新解析 YAML；**session 映射与 ban 表默认保留**（只更新配置项）。  
`persist_state=true` 时磁盘状态 **每个进程只加载一次**，避免 reconfigure 用旧文件覆盖内存。落盘有 **≥10s** 节流；shutdown 会强制 flush。  
若需要清空状态，重启插件进程或删除 state 文件。

---

## 5. 构建

需要与运行环境相同的 `GOOS/GOARCH`。生产 Dokploy 镜像一般为 **linux/amd64**。

```bash
cd go

# 本地校验（纯逻辑测试，不需要 cgo）
go test ./...

# 构建动态库（需要 CGO；在 linux/amd64 上原生编最省事，例如 WSL）
CGO_ENABLED=1 go build -buildmode=c-shared -o ../bin/xai-smart-router.so .

# 打商店/手动安装包（文件名需符合 CPA 约定）
mkdir -p dist
cp ../bin/xai-smart-router.so dist/xai-smart-router.so
cd dist && zip xai-smart-router_0.1.0_linux_amd64.zip xai-smart-router.so
# 可选：sha256sum 生成 checksums.txt 上传到同一次 Release
```

安装路径约定：

```text
plugins/linux/amd64/xai-smart-router-v0.1.0.so
```

开发时若对照 CLIProxyAPI 源码编译，可在 `go.mod` 使用：

```go
replace github.com/router-for-me/CLIProxyAPI/v7 => /path/to/CLIProxyAPI
```

发布到独立仓库时，请删掉或注释本地 `replace`，改用公开模块版本（或 vendor）。

---

## 6. 部署清单（Dokploy / 官方镜像）

1. 商店安装或放入 `plugins/linux/amd64/xai-smart-router-v0.1.0.so`  
2. 写入 `plugins.configs.xai-smart-router`（见「安装方式」）  
3. 关闭其它 Scheduler 插件  
4. 调整宿主 `routing` / `max-retry-credentials`  
5. 重启后观察：  
   - `used auth` 数量是否上升  
   - 同一 auth 是否不再被 free-usage 连环打穿  
   - 面板成功率是否改善（幅度受剩余额度限制）

---

## 7. 验收标准

| 场景 | 期望 |
|------|------|
| 10 个不同 `X-Session-ID` 并发 | 绑定到多个不同 auth（`prefer_never_used` 时优先冷号） |
| 同 session 连续请求 | 同一 auth（可用时） |
| 模拟 free-usage body | 该 auth 在 `ban_quota_seconds` 内不再被 pick |
| 模拟 RPS 429 | 短 ban；成功或到期后可恢复 |
| 模拟 401/403 | 长 ban |
| ready 全被 ban | `Handled=false`，宿主兜底，不崩 |

**不承诺：** 当全站 token 需求 ≫（可用未冷却号 × ~2M/日）时仍有高面板成功率——那是容量问题。

---

## 8. 目录结构

```text
cpa-plugin-xai-smart-router/
  README.md
  LICENSE
  registry.json             # CPA 插件商店元数据
  go/
    go.mod
    main.go                 # C ABI 导出
    rpc.go                  # 方法分发 / 注册
    config.go
    session.go
    ban.go
    pick.go
    usage.go
    state.go
    logutil.go
    *_test.go
  bin/                      # 本地构建产物（gitignore）
```

---

## 9. 实现阶段

| 阶段 | 内容 | 状态 |
|------|------|------|
| Phase 1 MVP | Scheduler/Usage 核心 + 单测 | **完成** |
| Phase 2 | linux/amd64 构建 + GitHub 发布 | **进行中** |
| Phase 3 | Management API 看板 / 手动 unban | 可选 |
| Phase 4 | token 预算 least-used 增强 | 可选 |

### 本地验证

```bash
cd go
go mod tidy
make test
make build-local   # 需本机 CGO；WSL linux/amd64 可直接用于生产镜像
```

---

## License

MIT — 见 [LICENSE](LICENSE)。
