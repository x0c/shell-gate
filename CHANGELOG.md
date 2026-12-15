# Changelog

## v0.5.0

### English

- Add native Windows ConPTY terminal support (`shell-gate pty` and `shell-gate agent --ttyd builtin`), Scheduled Task installer, origin enforcement in standalone mode, sorted Unicode environment blocks, zero-copy output framing and graceful session teardown.
- Probe lightweight `GET /token` for upstream health checks instead of downloading full terminal HTML, treat non-2xx responses as probe failures, fix `probe.lastAgeMs` reporting, use lock-free `runtime/metrics` heap reads and atomic health summaries.
- Harden backend security, concurrency and storage: bound concurrent Argon2id allocations, prevent global passkey/password map exhaustion DoS, guard `GET /logout` against cross-site CSRF, eliminate OIDC discovery lock contention during network I/O, fix PostgreSQL advisory lock leaks on pooled connections, scope TOTP challenge cleanup per account and split storage infrastructure cleanly.
- Prevent tunnel agent goroutine/socket leaks on disconnect, strip `SHELL_AGENT_*` secrets from hook environments, enforce write deadlines on control responses and respect context cancellation in stream open.
- Upgrade workspace UI to `@x0c/ui` v0.5.2, consolidate top-right actions (including terminal screenshot copy) into a single menu, fix mobile soft-keyboard viewport unlock, eliminate background network-panel re-render storms and harden async tab/machine/passkey/edge lifecycles.

### 简体中文

- 新增原生 Windows ConPTY 终端支持（`shell-gate pty` 与 `shell-gate agent --ttyd builtin`）、计划任务安装脚本、独立模式 Origin 校验、按规范排序的 Unicode 环境变量块、零拷贝输出帧缓冲与优雅会话关闭。
- 上游健康探测改用轻量 `GET /token` 替代拉取完整终端 HTML，非 2xx 响应正确记为失败，修复 `probe.lastAgeMs` 上报，采用无锁 `runtime/metrics` 采集堆内存并提供单锁一致的健康快照。
- 加固服务端安全、并发与存储层：限制并发 Argon2id 内存分配，防止通行密钥/密码限流表被匿名请求填满锁死，拦截跨站 `GET /logout` CSRF，消除 OIDC Discovery 网络请求期间的持锁阻塞，修复 PostgreSQL advisory lock 在连接池中的泄漏，将 TOTP 挑战过期清理收敛至单账号并拆分存储模块。
- 修复反向隧道断连时的本地连接与 goroutine 泄漏，剥离唤醒/租约钩子继承的 `SHELL_AGENT_*` 环境变量，为控制响应补齐写超时并让 `openStream` 响应上下文取消。
- 工作台前端升级至 `@x0c/ui` v0.5.2，右上角操作（含终端截图复制）统一收进菜单，修复移动端软键盘收起后视口锁死、网络面板关闭时的后台重渲染风暴，以及标签/机器/通行密钥/边缘选路的异步竞态与生命周期问题。

## v0.4.0

### English

- Add the native HTTPS/WSS reverse tunnel (`shell-gate agent`) for NAT terminal upstreams, wake hooks, lease hooks and presence checks over TCP 443, with wall-clock jump recovery on wake and automatic fallback to direct upstream URLs.
- Renew Mac sleep leases while terminal tabs remain connected and document issuer-only OIDC cutover safeguards for shared multi-edge deployments.
- Rewrite the login, edge-selection and terminal workspace frontend using React 19, TypeScript, Vite, Tailwind CSS v4 and `@x0c/ui` Flat Monochrome components while preserving canvas rendering, live theme broadcast, per-machine tabs, non-modal network diagnostics, self-service TOTP and mobile keyboard ownership.
- Require Go 1.26.11+ for the `net/http` `MaxBytesReader` race fix (`GO-2026-6859`).

### 简体中文

- 新增原生 HTTPS/WSS 反向隧道（`shell-gate agent`），支持通过 TCP 443 接入 NAT 后的终端上游、唤醒与租约钩子及在家检测，支持唤醒时钟跳变快速重连及离线回退直连上游。
- 为保持连接的终端 Tab 续期 Mac 防睡租约，并补充多边缘共享部署切换仅 SSO 发行方的保护说明。
- 基于 React 19、TypeScript、Vite、Tailwind CSS v4 与 `@x0c/ui` Flat Monochrome 组件重写登录、边缘选路与终端工作台前端，完整保留 canvas 渲染、无刷新主题广播、按机器 Tab 恢复、非模态网络诊断、自助 TOTP 与手机键盘保焦契约。
- 构建要求升级至 Go 1.26.11+，包含 `net/http` `MaxBytesReader` 竞态安全修复（`GO-2026-6859`）。

## v0.3.3

### English

- Add OIDC alongside the existing password/passkey provider with `SHELL_SSO_ENABLED=true`; preserve the original login entry, credentials, token exchange and session key. Keep explicit SSO-only deployments supported.
- Allow the registered OIDC client to select Basic or POST token-endpoint authentication, and keep Account security's title and Close action visible while scrolling short screens.

### 简体中文

- 通过 `SHELL_SSO_ENABLED=true` 在现有密码或通行密钥登录之外增加 OIDC，保留原登录入口、凭据、令牌交换和会话密钥；继续支持明确配置的仅 SSO 部署。
- 支持按 OIDC 客户端的实际注册选择 Basic 或 POST 认证；账号安全窗口在较矮屏幕滚动时始终显示标题和关闭按钮。

## v0.3.2

### English

- Clear the account-security loading announcement after status arrives and give narrow-screen security actions 44-pixel hit targets.
- Verify authenticator enrollment, recovery-code copy/download, keyboard dismissal/focus restoration, invalid-code feedback and recovery login in a real browser at desktop, 390px and 320px widths. Document existing-deployment OIDC rollout safeguards.

### 简体中文

- 修复账号安全状态加载完成后仍保留加载提示的问题，手机端安全操作按钮提供 44 像素点击高度。
- 在真实浏览器验证认证器配置、恢复码复制与下载、键盘关闭与焦点恢复、动态码错误提示和恢复码登录，并检查桌面、390 与 320 像素宽度；补充现有部署切换 OIDC 的保护步骤。

## v0.3.1

### English

- Add optional per-account TOTP 2FA with local QR/manual setup, confirmation before activation, ten one-use recovery codes, regeneration and disable controls in Account security.
- Require the second step across password, passkey, OIDC and external-token sign-ins once enabled. Protect against replay and concurrent reuse with database-backed consumption, lockouts and version-bound sessions. Password recovery preserves 2FA.
- Encrypt authenticator seeds, audit factor changes and provide a local operator reset command. Document key backup and shared-database operation. Return a temporary service error for authentication-storage outages and reject unsupported local IP origins during configuration checks.

### 简体中文

- 新增用户自行开启的 TOTP 两步验证，支持本地生成二维码和手动密钥、确认动态码后开启、十个一次性恢复码，以及账号安全窗口内的恢复码更新和关闭操作。
- 开启后，密码、通行密钥、OIDC 和外部令牌登录均需第二步验证。数据库统一防重复使用与并发消费，持久化失败次数，并通过版本校验撤销旧会话；密码恢复保留两步验证。
- 加密认证器密钥、审计安全变更，提供本地管理员重置命令，补充密钥备份和共享数据库说明。认证存储故障返回服务暂不可用，配置检查提前拒绝本地登录不支持的 IP 访问地址。

## v0.2.0

### English

- Add optional generic OIDC SSO with Discovery, Authorization Code + S256 PKCE, maintained token verification, exact email allowlists and subject-bound UserInfo. Local password and passkey login remain available in local mode.
- Harden email verification, authorized-party/subject checks, provider HTTP transport, login-state cleanup and provider-bound gateway sessions; support apex callbacks and same-edge origins. Pass SSO settings through Compose.
- Give SSO a clear primary sign-in action, visible provider context, redirect feedback, back-navigation recovery and retryable configuration errors; retain the existing desktop/mobile layout.
- Require Go 1.26.10 for the crypto/x509 certificate-distrust security fix.

### 简体中文

- 新增可选通用 OIDC SSO，支持 Discovery、授权码与 S256 PKCE、成熟库令牌校验、精确邮箱白名单及绑定同一账号的 UserInfo。本地模式继续提供密码和通行密钥登录。
- 加固邮箱验证、授权方与账号声明、身份源 HTTP 传输、登录状态清理和绑定身份源的门禁会话；支持 apex 回调和边缘同站请求，Compose 传递 SSO 配置。
- 突出 SSO 主登录入口，显示身份源信息，提供跳转反馈、浏览器返回恢复及配置加载失败重试，保留现有桌面与手机布局。
- 构建要求升级至 Go 1.26.10，包含 crypto/x509 证书信任安全修复。

## v0.1.5

### English

- Log once when all upstream machines become unreachable at the same time (and once on recovery), pointing at the edge egress path instead of each upstream; expose the latest probe error per machine in `GET /api/machines` so timeouts, refusals and auth rejections are distinguishable without reading gateway logs.
- Add an edge-egress troubleshooting record for a single edge losing all machines at once while another edge stays healthy (two-ended packet capture, conntrack double sampling, underlay protocol matrix).

### 简体中文

- 全部上游机器同时不可用时记一行日志（含机器名，恢复时再记一行），直接指向边缘出口方向而非逐台排查上游；`GET /api/machines` 每个条目新增最近探测错误文本，超时、拒绝、鉴权失败无需翻网关日志即可区分。
- 新增单边缘全部机器同时变红、另一边缘正常的排障记录（两端抓包、conntrack 双采样、underlay 协议矩阵）。

## v0.1.4

### English

- Keep embedded terminals fitted after browser zoom and asynchronous renderer changes; align mouse clicks and text selection with the stretched character grid.
- Clarify Mac wake-failure diagnostics and the storage/swap exhaustion incident.

### 简体中文

- 修复网页缩放及渲染尺寸异步变化后的终端填充，确保点击和文字选区与画面中的字符对齐。
- 补充 Mac 唤醒失败的诊断方法及磁盘、交换空间耗尽事件的归因。

## v0.1.3

### English

- Generalize deployment documentation: site-specific topology names, home-automation entity names, production paths and account details are replaced with generic gateway/relay/presence roles and example paths. No behavior change.

### 简体中文

- 泛化部署文档：站点拓扑实名、家庭自动化实体名、生产路径和账号细节全部换成通用网关/中继/presence 角色与示例路径。无行为变更。

## v0.1.2

### English

- Normalize release archive metadata to exclude the build account and make package timestamps reproducible.

- Keep valid zero-duration TCP samples and enforce portable source checkouts and executable-hook validation.

- Standalone email/password sign-in, optional passkeys, one-use operator invitations, password recovery and persistent sessions.
- Default SQLite storage, optional PostgreSQL and external GoTrue adapters; no private module checkout or browser CDN.
- Optional Docker Compose gateway + ttyd deployment and HTTPS override.
- Account-isolated workspace/diagnostics, transactional audit records, stricter origins and upstream credential stripping.
- Modular server boundaries, reusable deployment scripts, privacy-reviewed public source, platform installers and checksummed local release packages.
- Preserve per-machine tab selection, persistent tabs, interactive login shells, canvas rendering and mobile keyboard behavior.

### 简体中文

- 清理发行包中的构建账号信息，并固定打包时间，便于复现与核验。

- 保留有效的零耗时 TCP 样本，并统一跨平台源码换行与可执行脚本校验。

- 提供本地邮箱密码登录、可选通行密钥、一次性邀请、密码恢复和持久会话，可以独立部署。
- 默认使用 SQLite，可选 PostgreSQL 和外部 GoTrue 适配器；不依赖私有模块或浏览器 CDN。
- 提供可选的 Docker Compose 门禁与 ttyd 完整部署，以及 HTTPS 配置。
- 隔离账号工作台和诊断数据，数据修改同步记录审计，严格校验来源并移除上游转发中的门禁凭据。
- 拆分服务端职责，提供可复用部署脚本、经过隐私审查的公开源码、跨平台安装器和带校验和的本地发行包。
- 保留按机器切换与恢复 Tab、持久 Tab、交互登录壳、canvas 渲染和手机键盘行为。
