# AGENTS.md — 给编码代理的项目说明

本文件面向在本仓库工作的编码代理（以及新加入的开发者）。用户文档见 [README.md](README.md) 与 [CERTIFICATES.md](CERTIFICATES.md)；文档统一使用中文，新增或修改文档时保持中文。

## 1. 项目概述与目标

- **用途**：转发 TVB 无线新闻台（`https://news.tvb.com/tc/live/C`）的 HLS 直播，供家中电视/播放器（VLC 3.0.24、mpv，以及 `android/` 中的 Google TV 桌面客户端）稳定观看。
- **只转发，不转码**：程序不编码、不解码、不修改分片字节和 PTS/DTS；只改写播放列表中的 URL、选择画质并对齐音视频起播点。
- **上游统一走代理**：官方接口、主/子清单、分片、密钥全部经过 `proxy`（默认 `http://127.0.0.1:7897`）。
- **安全默认开启**：默认 **HTTPS + 登录认证**：播放器用独立账号的 Basic 认证（Argon2id），TV app 用设备密钥换取的令牌。缺少证书，或既没有可用的密码账号也没有有效的 `.devices.json` 时拒绝启动，绝不回退为公开 HTTP；`auth.enabled` 要求 `tls.enabled`。
- **单一静态二进制**：Go 1.26，`CGO_ENABLED=0`，Windows x64 / Linux amd64 / Linux arm64。自带服务管理（Windows SCM / systemd），不再需要 Caddy、lego 或第三方服务封装；TLS 由程序自身终止，证书由程序自己签发、续期并热加载。
- **生产现状**：已在 Windows Server 2025 上长期运行（过去由 Caddy 终止 HTTPS、第三方封装工具做服务），现迁移为程序自带 TLS 和原生服务。

## 2. 架构与数据流

```text
播放器 ──HTTPS──▶ tls（GetCertificate 热重载）
              ──▶ hlsEntryRedirect（/live.m3u8 → /hls/live.m3u8）
              ──▶ auth（/hls/ 的 Bearer 令牌；其余 Basic + Argon2id，缓存/限流）
                     ├─▶ /bind、/device/*（仅当 .devices.json 存在）
              ──▶ relay.ServeHTTP（server.go 路由）
                     │
   /hls/live.m3u8 ───┼─▶ source 解析官方接口 → 签名主清单 URL（过期/401/403 自动刷新）
   /hls/playlist/i/j ┤   fetcher 取主清单 → quality 选档 → playlist 改写
                     │   sync 由视频+默认音轨 PROGRAM-DATE-TIME 选共同起播锚点
                     │   （写入子清单 URL 的 start 查询参数，子清单输出 EXT-X-START PRECISE=YES）
   /hls/asset?u&sig ─┴─▶ HMAC 校验 → fetcher（缓存/合并/重试）→ 分片/密钥/init
                          prefetch：每份媒体清单末尾若干分片后台预取
上游 ◀── transport（仅 TVB 密钥地址启用旧 RSA 套件）◀── HTTP 代理
```

要点：

- **source**：按官方播放器所用的公开接口解析签名 HLS 地址；共享 `CookieJar`（主清单响应设置 `hdntl` Cookie）；并发刷新合并为一次请求，刷新属于服务上下文；地址未过期时后台刷新，失败则沿用旧地址，15 秒后再试；`source` 配置非空时直接使用。
- **fetcher**：完整对象 LRU 缓存（`cache_mb`）、同 URL 并发下载合并（singleflight）、对临时网络错误与 408/429/5xx/不完整响应重试（`retries` 非 0 时分片持续约 12 秒、播放列表约 4 秒——播放器会再叠加自己的重试，过长会触发 TV app 的 45 秒看门狗；等待重试时不占下载名额）、响应头 10 秒（播放列表 6 秒）/数据停顿 5 秒即换连接、`connections` 并发上限（不要设 `MaxConnsPerHost`，否则卡死的代理 CONNECT 会占满名额）。共享下载属于服务上下文，一个播放器断开不会取消其他人等待的分片。截断对象从不发给播放器。
- **playlist**：保持上游时间线，只把 HTTP(S) 资源改写为本地路由；非 HTTP 方案（`skd:`、`data:`）原样保留；子清单用"主清单中的索引路径"表示（`/hls/playlist/0/1.m3u8`），CDN 令牌过期时播放器 URL 不变。
- **quality**：按广告的分辨率选择 `720p` / `1080p` / `auto`（`auto` 受 `max_bandwidth` 限制），保留音轨/字幕组映射；缺档时选较低档，否则选最低档。
- **sync**：视频 TS 不含音频，音轨独立；CDN 音视频窗口可能相差一个分片，因此用 `PROGRAM-DATE-TIME` 选共同起播时刻。缺少可靠锚点、嵌套或锚点离开窗口时保留原时间线。
- **server**：路由 `/`、`/healthz`、`/stats`、`/hls/live.m3u8`、`/hls/playlist/...`、`/hls/asset`；全部资源在 `/hls/` 下，便于 VLC 复用凭据；asset URL 由进程随机密钥 HMAC-SHA256 签名，防止被当作开放代理。只允许 GET/HEAD；整个服务端唯一读取请求正文的是 `POST /bind`（最多 1 KiB），由 `auth` 在到达 relay 之前处理。
- **auth**：账号文件每秒最多重读一次（检测原子替换）；成功凭据缓存 24 小时；每 IP 每分钟 5 次失败，每分钟 30 次校验、同时最多 2 次 Argon2id 计算，超限返回 429；可信来源（局域网、30 天内登录成功的 IP）使用独立的校验额度，可信只影响限额，绝不免除密码。不信任 `X-Forwarded-Proto`。没有可用的密码账号但有有效的 `.devices.json` 时，不做任何 Argon2id 计算，401 只带 `WWW-Authenticate: TVB-Device`；账号文件损坏时也能启动，密码登录返回 503。未登录访问 `/healthz` 必须是 401：已安装版本的 `update` 靠它判断服务正常。
- **devices**（TV app 登录）：以下路由只在 `.devices.json` 存在时启用，否则与没有此功能时完全一样；文件损坏时返回 503，绝不当作不存在，Basic 不受影响。没有绑定任何电视的文件也算有效。
  - `GET /device/challenge` 返回 60 秒内有效的无状态随机数；`GET /device/token` 校验设备签名（EC P-384 或 P-256，SHA-384），返回 1 小时的令牌，30 分钟后续期。先做便宜的检查，只为已绑定的设备验签。令牌只以哈希存在内存中，服务重启即失效，新令牌使旧令牌在 60 秒后失效。签名绑定 `tls.server_name`。
  - 令牌只用于 `/hls/` 下的 `live.m3u8`、`playlist/`、`asset`、`healthz`，不能读取 `/stats`。令牌无效按未登录计数，不占密码失败额度。
  - `GET/POST /bind` 是中文绑定页，唯一的脚本只整理邀请码的写法（CSP 按哈希放行，没有它也能提交）。它核对设备编号算出的核对码并使用一次性邀请码；每 IP 每分钟 5 次失败，额度与密码登录分开。
  - 每个账号名一台设备、最多一个未用邀请；名字与 `.users.json` 无关。`devices` 命令和服务进程都会写文件，必须经过 `updateDeviceDatabase`（加锁、重读、原子替换），约 1 秒生效。
- **guard**：每 IP 与总连接数上限（为可信来源预留名额），名额满时断开最早的未登录连接，绝不断开已登录的，也不为陌生来源断开可信来源；关闭认证时只拒绝新连接；TLS 握手失败只计数，每 5 分钟汇总一行日志，含来源 IP，不含用户名。
- **tls**：最低 TLS 1.2；SNI 必须存在且等于 `tls.server_name`（配置为 IP 时可以没有）；约每 5 秒在新握手时尝试重载 PEM，失败时保留上一对有效证书，过期证书绝不继续提供。
- **service**：`tvb-transfer service install|uninstall|start|stop|restart|status|print-unit`。Windows：LocalSystem、自动（延迟启动）、恢复策略 5s/10s/30s、日志 `logs\<name>.log`（10 MiB 轮转 3 份）+ 事件日志；启动在证书加载和端口绑定后才报告 Running。Linux：生成加固的 systemd unit（`ProtectSystem=strict`，只有配置目录可写，`Restart=on-failure`），日志走 journald；默认用 `$SUDO_USER`，root 必须显式 `-user root`。
- **证书续期**：`tvb-transfer cert setup|renew|status`，内置 lego v5 库 + AliDNS DNS-01。服务内每 12 小时左右检查一次，失败只记日志，绝不影响播放。启动时证书无效但已设置续期的，照常启动、拒绝所有连接并立即续期，绝不回退为明文。凭据在 `.secrets/`，ACME 账号和证书状态按 lego 的目录格式存在 `.acme/`，部署到 `tls.cert_file`/`tls.key_file`。旧脚本 `issue-renew-cert.ps1` / `.sh` 使用相同的目录和锁文件，两者必须能以任意顺序运行；续期后必须同时更新 `.acme/certificates/`，否则旧脚本会把旧证书部署回来。
- **安装向导**：`tvb-transfer setup` 只串联已有功能，用简体中文提问（`cert setup` 也是；日志和其他命令用英文）。没有服务时，上游测试后即保存配置，便于重试；已有服务时，配置与重启一起生效，失败则恢复配置和证书。写配置时省略默认的 `auto_renew`、`dns_resolvers`，否则旧版本无法读取、不能回退。不停用、不删除其他软件，只提示；不放宽用户已收窄的防火墙来源限制。Linux 上以 root 运行，每一步之后把新文件交给服务用户，不改动安装目录以外文件的所有者。
- **升级**：`tvb-transfer update` 经代理下载 Release，验签、核对校验值，用新程序执行 `version` 和 `check -config`，再停止服务、替换、启动并持续探测 `/healthz`，失败则换回旧程序。默认只提示新版本，不自动升级。**已安装的旧版本依赖以下约定，修改会使它们无法升级**：资产名 `SHA256SUMS.txt`、`SHA256SUMS.txt.sig`、`tvb-transfer-<os>-<arch>.tar.gz|.zip`，包内路径 `tvb-transfer-<os>-<arch>/tvb-transfer[.exe]`，子命令 `version` 和 `check -config`，签名密钥 `release-key.pub`（即 TV app 的签名密钥）。

### 文件职责表

| 文件 | 职责 |
| --- | --- |
| `main.go` | 入口；子命令分发（`setup`、`users`、`devices`、`cert`、`check`、`update`、`version`、`tls-check`、`service`）；组装 HTTP 客户端、relay、TLS、认证并运行 HTTPS 服务；信号/SCM 优雅退出 |
| `config.go` | 配置结构、默认值、`config.json` 查找（程序旁 → 当前目录）、严格 JSON 解析（拒绝未知字段与 null）、CLI 覆盖、校验、相对路径解析 |
| `source.go` | 解析官方接口得到签名 HLS 主清单地址；过期与强制刷新；URL 校验 |
| `fetcher.go` | 上游下载：缓存、请求合并、重试、并发限制、统计、错误脱敏 |
| `transport.go` | 仅对 TVB 密钥 HTTPS 地址启用 `TLS_RSA_WITH_AES_128_CBC_SHA` 的专用传输 |
| `playlist.go` | HLS 播放列表改写（URI 与属性中的 URI）、码率上限、预取列表 |
| `quality.go` | 按分辨率选择视频变体 |
| `sync.go` | 音视频共同起播锚点、`EXT-X-START PRECISE=YES`、`start` 查询参数 |
| `server.go` | relay 路由、清单遍历、签名 asset、401/403 时刷新上游授权、预取工作者、旧入口跳转 |
| `auth.go` | Basic 认证中间件：账号热重载、凭据缓存、限流、429/401 响应 |
| `guard.go` | 可信来源、连接数限制、异常来源统计与日志汇总 |
| `devices.go` | `.devices.json` 读写：绑定、邀请码、设备编号和核对码 |
| `device_auth.go` | TV app 登录：随机数、验签、令牌、Bearer 请求 |
| `bind.go` / `bind.html` | 绑定页面 `/bind` 及其 CSP |
| `devices_cli.go` | `devices` 子命令：`invite`、`add`、`revoke`、`list` |
| `accounts.go` | 账号数据库读写：严格 JSON（`readAccountJSON` 与 `devices.go` 共用）、重复键检测、加锁事务、同目录临时文件原子替换 |
| `password.go` | Argon2id 哈希/校验、参数解析上限、密码强度 |
| `users_cli.go` | `users add|passwd|disable|enable|list`；密码只从交互终端读取 |
| `tls_server.go` | 证书加载与校验、SNI 检查、热重载 |
| `cert_manager.go` / `cert_cli.go` | 证书签发、续期循环、部署与状态；`cert` 子命令 |
| `files_unix.go` / `files_windows.go` | 私密目录权限、与旧脚本共用的锁、文件属主 |
| `release_client.go` / `release-key.pub` | 查找、下载并验证 Release；内置的签名公钥 |
| `setup.go` | `setup` 安装向导：步骤、提问、写配置、失败恢复和本机验证 |
| `setup_windows.go` / `setup_linux.go` / `setup_other.go` | 向导用到的系统操作：权限、端口占用、服务用户、防火墙、删除旧续期任务 |
| `update.go` | `update` 子命令：替换程序、健康检查、回退 |
| `version.go` | 版本号，由发布构建写入，默认 `dev` |
| `probe.go` | `-probe` 上游诊断：画质、分片耗时、密钥/init 可达性 |
| `service.go` | `service` 子命令参数解析与平台控制器接口 |
| `service_windows.go` | Windows SCM：服务运行（`svc.Run`）、安装/卸载/启停/状态、恢复策略、事件日志 |
| `service_systemd.go` | systemd unit 模板渲染（路径安全检查、加固项）与 `systemctl` 操作 |
| `service_linux.go` | Linux 平台绑定到 systemd 控制器 |
| `service_other.go` | 其他平台：服务子命令返回不支持 |
| `service_log.go` | Windows 服务日志的按大小轮转写入器 |
| `*_test.go` | 单元/集成测试（`hls_auth_integration_test.go` 用临时 CA 覆盖 HTTPS+认证的完整 HLS 流程；`service_windows_test.go` 仅 Windows 编译） |
| `service_update_test.go`、`testdata/broken/`、`setup_test.go` 的 `TestServiceSetup` | 在一次性 CI 机器上对真实系统服务测试安装向导、升级和回退，本地自动跳过 |
| `tools/notices/main.go` | 生成 `THIRD_PARTY_NOTICES.txt`；依赖变化后必须重新运行，否则打包失败 |
| `tools/release/main.go` | 跨平台打包：交叉编译、PE/ELF 架构检查、zip/tar.gz、`SHA256SUMS.txt` |
| `build-release.ps1` | Windows 下调用 `go run ./tools/release` 的包装脚本（本地 `.tools/` 缓存） |
| `run.ps1` | Windows 本地构建并运行；服务占用程序时提示先停止 |
| `clean-generated.ps1` | 删除 `.research/`、`.tools/` 等生成目录 |
| `enable-public-access.ps1` | Windows 防火墙：按 `listen_port` 只放行本程序的入站 TCP |
| `issue-renew-cert.ps1` / `issue-renew-cert.sh` | 旧的续期方式（外部 lego + 计划任务），保留用于删除旧任务和备用 |
| `deploy/systemd/tvb-transfer-renew.{service,timer}` | Linux 续期 timer 模板（由 `.sh --mode schedule` 渲染） |
| `android/` | Google TV 桌面客户端"直播桌面"（Kotlin + Media3），结构见 [android/README.md](android/README.md)；不进入 Go 发布包 |
| `android/design/` | 界面和动效的规格：浏览器里可以操作的原型 `index.html`，说明及 app 与原型的差异 `DESIGN.md`，电视横幅的生成工具 `Banner.java`；已在 app 和两个手机页面中实现（维护页「显示」的新版式除外），不进入任何构建 |
| `.github/workflows/ci.yml` | PR 与 `main` 的检查、测试和构建；同时被发版流程复用 |
| `.github/workflows/release.yml` | 在 `main` 上手动运行并填写版本号：签名 TV app 和校验值列表，创建 `vX.Y.Z` 标签，把服务端发布到 GitHub Release；TV app 加密后只作为运行产物保留 14 天 |
| `.github/workflows/emulator.yml`、`android/e2e/` | 在带硬件加速的 Google TV 模拟器上，用真实服务端和合成测试流做 TV app 端到端测试 |
| `.github/actions/setup-android/`、`.github/scripts/check-apk.sh` | CI 的 Android 工具链安装；检查 APK 的签名、包名、版本、HOME 声明和写入的服务器地址 |
| `.github/scripts/seal-apk.sh` | 用密码把 APK 加密为 7-Zip 压缩包，文件名也加密 |
| `.github/scripts/SignFile.java` | 用 TV app 密钥签名 `SHA256SUMS.txt` |
| `.github/rulesets/main.json` | `main` 分支保护规则，由仓库管理员在网页导入 |
| `config.example.json` | 公开配置模板（发布包中作为 `config.json`） |
| `README.md` / `CERTIFICATES.md` / `THIRD_PARTY_NOTICES.txt` / `LICENSE` | 用户文档、证书文档、第三方许可、本项目 MIT 许可 |

## 3. 配置

配置查找顺序：`-config` 显式路径 → 可执行文件旁 `config.json` → 当前目录 `config.json` → 内置默认值（仍强制 HTTPS+认证）。JSON 中的未知字段、`null`、多个对象都会报错；CLI 选项覆盖文件中的同名项。证书和账号文件的相对路径**相对配置文件所在目录**（无配置文件时相对程序目录）。`.devices.json` 固定在该目录，没有配置项：旧版本的严格解析会拒绝新字段，使配置不能回退。

| JSON 字段 | CLI | 默认值（`config.go`） | 约束 / 说明 |
| --- | --- | --- | --- |
| `listen_host` | `-listen host:port` | `0.0.0.0` | 本机接口地址；不能带端口或 scheme |
| `listen_port` | 同上 | `18080` | 1–65535 |
| `proxy` | `-proxy` | `http://127.0.0.1:7897` | HTTP(S) 代理 URL，无路径/查询 |
| `page` | `-page` | `https://news.tvb.com/tc/live/C` | 绝对 HTTP(S) URL |
| `source` | `-source` | 空 | 非空时直接作为上游 HLS 地址 |
| `quality` | `-quality` | `720p`（模板为 `1080p`） | `auto` / `720p` / `1080p` |
| `max_bandwidth` | `-max-bandwidth` | `0` | 0–1e9 bit/s，仅 `auto` 生效 |
| `live_delay` | `-live-delay` | `30s` | 0s–5m；`0s` 保留上游起播设置 |
| `cache_mb` | `-cache-mb` | `64` | 1–2048 MiB |
| `timeout` | `-timeout` | `30s` | 1s–5m，含重试 |
| `retries` | `-retries` | `2` | 0–5 |
| `connections` | `-connections` | `6` | 1–64；为 1 时 `prefetch` 必须为 0 |
| `prefetch` | `-prefetch` | `4` | 0–16 |
| `tls.enabled` | — | `true` | |
| `tls.server_name` | — | `tvb.example.com` | 证书须覆盖；不带端口/scheme；证书脚本也读取它，仍为占位符时拒绝运行 |
| `tls.cert_file` | — | `.certs/fullchain.pem` | |
| `tls.key_file` | — | `.certs/privkey.pem` | |
| `tls.auto_renew` | — | `true` | 运行过 `cert setup` 后才起作用；不写入模板 |
| `tls.dns_resolvers` | — | `223.5.5.5:53` | 逗号分隔的 IP 或 IP:端口；不写入模板 |
| `auth.enabled` | — | `true` | 要求 `tls.enabled` |
| `auth.users_file` | — | `.users.json` | |
| — | `-config` | 见上 | |
| — | `-probe` / `-probe-segments` | `false` / `6` | 1–60；`-probe` 不监听，可在无证书/账号时运行 |

### 默认路径（均相对安装目录/配置目录）

| 路径 | 内容 | 入库 |
| --- | --- | --- |
| `config.json` | 本地部署配置 | **否**（`.gitignore`）；从 `config.example.json` 复制 |
| `.config.json.bak` | 安装向导修改配置前的备份 | **否** |
| `config.example.json` | 公开模板 | 是 |
| `.certs/fullchain.pem`、`.certs/privkey.pem` | 生产证书与私钥 | **否** |
| `.certs-staging/` | 测试 CA 证书 | **否** |
| `.users.json`（及 `.users.json.lock`） | 账号 Argon2id 哈希 | **否** |
| `.devices.json`（及 `.devices.json.lock`） | 已绑定的电视、邀请码哈希 | **否** |
| `.secrets/` | 阿里云 AccessKey（明文，靠目录权限保护） | **否** |
| `.acme/`、`.acme-staging/` | lego ACME 账号与证书状态 | **否** |
| `logs/` | Windows 服务日志 | **否** |
| `dist/`、`*.exe`、`/tvb-transfer`、`/tvb-transfer.old`、`.update-*/`、`lego`、`lego.exe`、`.tools/` | 构建产物与工具 | **否** |
| `android/**/build/`、`android/.gradle/`、`android/.kotlin/`、`android/local.properties`、`*.apk`、`*.aab` | Android 客户端构建产物与本地设置 | **否** |
| `*.jks`、`*.keystore`、`*.p12`、`*.pfx`、`keystore.properties`、`tv.json` | Android 签名密钥、旧版 app 含播放密码的配置文件 | **否** |

旧版本使用 `certs/`、`users.json`，`.gitignore` 中仍保留这些旧路径作为安全网；迁移说明见 README"从旧版本迁移"。

## 4. 构建、测试、发布、服务安装

```bash
export PATH=$HOME/sdk/go/bin:$PATH        # 本开发环境的 Go 工具链位置
gofmt -l .                                 # 必须为空
go vet ./...
GOOS=windows go vet ./...
GOOS=linux GOARCH=arm64 go vet ./...
go test -count=1 ./...
GOOS=windows go test -c -o /dev/null .     # Windows 测试编译检查（含 service_windows_test.go）
go build -trimpath -ldflags="-s -w" -o tvb-transfer .
```

- 提交前以上命令必须全部通过。Windows 专属代码（`service_windows.go`）在 Linux 上只能做编译检查，不能代替真机验证；同理，在 Windows 上交叉编译 Linux 包不等于在 Linux 上实际运行过。
- Android 客户端（改动 `android/` 时必须全部通过；需要 JDK 17+ 与 Android SDK，见 [android/README.md](android/README.md)）：

  ```bash
  cd android && ./gradlew :app:testDebugUnitTest :app:testReleaseUnitTest :app:lintDebug :app:assembleDebug
  ```

- 发布：`go run ./tools/release`（Windows 用 `.\build-release.ps1`），输出到 `dist/`：`tvb-transfer-windows-amd64.zip`、`tvb-transfer-linux-amd64.tar.gz`、`tvb-transfer-linux-arm64.tar.gz`、`SHA256SUMS.txt`。发布包按**明确文件列表**打包（见 `tools/release/main.go` 的 `releaseFiles`），`config.example.json` 作为 `config.json` 放入，从不读取本地 `config.json`、证书、账号或凭据。新增需要随包分发的文件时，同步修改该列表及 `tools/release/main_test.go`。
- CI 与发版（使用说明见 README"持续集成与发版"）：
  - 任务名统一用英文，格式为 `Target · Task`，例如 `TV App · Build`。`.github/rulesets/main.json` 按任务名要求检查通过，**改名、增删任务时两处同步修改**，并提醒管理员更新已导入的规则，否则 PR 无法合并。
  - 第三方 action 固定到完整提交号并注明版本；只使用 `actions/*` 官方 action。
  - TV app 的签名密钥只存在于 `release` 环境的 Secrets，仅供"Release · Sign"使用（签名 TV app 和 `SHA256SUMS.txt`）；同一环境还有 `LIVE_LAUNCHER_ORIGIN` 和 `LIVE_LAUNCHER_APK_PASSWORD`。服务器地址不公开：APK 只能以加密压缩包离开该任务，不进 Release 和 `SHA256SUMS.txt`，日志和错误信息也不得写出地址，读取前需仓库所有者批准；CI 用当场生成的一次性密钥验证 release 构建，且不上传该 APK。
  - 模拟器测试（`TV App · Emulator Test (...)`）耗时长，不是合并 PR 的必过检查；手动运行，或在开发分支改动该测试时自动运行。它构建的 APK 加入了测试 CA，绝不上传或发布；截图和日志会公开，只能使用合成流和临时账号。
  - Windows 测试任务按名字排除 3 个只适用于 Linux 路径的 systemd 测试，它们在两个 Linux 任务中运行。
  - 标签只由发版流程创建，不要手动推送。运行发版流程会公开发布，只有用户明确要求并给出版本号时才能触发：`gh api -X POST repos/{owner}/{repo}/actions/workflows/release.yml/dispatches -f ref=main -f "inputs[version]=1.2.3"`。签名审批由用户本人在网页完成，代理不得代为批准。
- 服务安装（详见 README"安装为系统服务"）：

  ```powershell
  # Windows，管理员 PowerShell，在安装目录
  .\tvb-transfer.exe service install
  .\enable-public-access.ps1
  ```

  ```bash
  # Linux
  sudo ./tvb-transfer service print-unit -user tvb   # 预览，不改系统
  sudo ./tvb-transfer service install -user tvb
  ```

- **开发环境中禁止**对真实系统运行安装器（`systemctl`、`sc.exe`、`schtasks`、`service install`、`setup`）、运行 lego、`cert setup`/`cert renew`，或访问网络；服务和脚本逻辑通过注入的假实现做测试（参见 `service_test.go` 的 `fakeController`、`testSystemd`）。

## 5. 安全与协作约定

- **绝不读取、打印、grep、复制或上传** `.certs/`、`.certs-staging/`、`.users.json`、`.devices.json`、`.secrets/`、`.acme/`、`.acme-staging/`、`config.json` 的内容；需要时只检查是否存在。测试中使用 `t.TempDir()` 生成的临时证书/账号。
- 不要提交任何密钥、证书、私钥、账号文件、本地配置或日志；新增本地数据路径时同时加入 `.gitignore`，并以 `.` 开头命名。
- 本仓库公开：文档、示例、测试和默认值中只使用占位值，例如域名 `tvb.example.com`、公网端口 `8443`、内网地址 `192.168.1.10`、阿里云 `YOUR_ALIBABA_CLOUD_ACCOUNT_ID`、`example.com`。不要写入真实域名、IP、账号名或主账号 ID。
- 保持安全默认：HTTPS+认证默认开启；不要加入明文回退、URL 中携带密码、命令行/环境变量传入播放密码、信任 `X-Forwarded-Proto` 等后门式便利。密码只通过交互终端输入。
- 修改默认路径或文件名时，同步更新：`config.go` 默认值、`config.example.json`、相关测试、`issue-renew-cert.ps1` / `.sh`、`deploy/systemd/` 模板、`tools/release`、`.gitignore`、README / CERTIFICATES / 本文件。
- 代码风格：gofmt；小而专注的文件；新逻辑配测试；系统交互（命令执行、时钟、环境变量、文件重命名等）做成可注入字段以便测试。注释用英文，用户文档用中文。
- 修改服务/续期行为时注意 Windows 与 Linux 双平台对称（参数命名：PowerShell `-CamelCase`，Bash `--kebab-case`）。

## 6. Google TV 桌面（launcher）客户端

> **状态：代码已实现（`android/`，应用名"直播桌面 Live Launcher"，包名 `io.github.bitterorange.livelauncher`），绑定登录和新界面已在 Google TV 模拟器（Android 14）上通过全部五组测试（home、recovery、quality、wireless、soak）。等待真机验收。** 部署步骤和真机检查表见 README"Google TV 桌面客户端（直播桌面）"，构建、签名和代码结构见 [android/README.md](android/README.md)。

界面和动效按 `android/design/` 的规格实现（见 [android/design/DESIGN.md](android/design/DESIGN.md)，其中列出了 app 有意与原型不同的地方）。改动提示画面、绑定画面、维护菜单或两个手机页面时以它为准，并保持原型里的文案与 `strings.xml`、`strings_elder.xml`、`bind.html`、`phone_page.html` 一致；新的差异写进 DESIGN.md 的表。原型里维护页「显示」的新版式（加载动画和文本风格各是一行选项方块）还没有实现到 app，两边现在的样子和实现时要一起改的地方也列在 DESIGN.md 里。

界面必须保持的规则：

- **一次等待一个加载动画**：从卡住或失败开始，到画面恢复为止，只用一个 `LoaderView`，不重新开始，也不换形状；随机选择只在新的等待开始时进行。遮罩在一次等待里只加深，不变浅。需要家人处理的画面不转圈。
- **提示逻辑集中在 `ui/PromptModel.kt`**，它不依赖 Android，只有信号和单调时间；`PromptLayer` 只负责画。不要在 `MainActivity` 里再加计时和文案判断。
- **`PlaybackController.stalledSince`** 是播放中开始缓冲的时刻，界面据此在 1.5 秒后变暗、4 秒后出字。`PlaybackStatus.Playing` 保持不变，直到看门狗或错误改变它；不要为了界面改动 `PlaybackStatus` 的形状。
- **关闭动画**：所有会动的东西都先问 `App.animationsEnabled()`（测试中默认关闭）；关闭时每个画面仍然完整。唯一的例外是 `QualityFade`，它由系统的动画开关直接结束。
- **持续的动画只在 `onDraw` 里画**，用 `invalidate` 推进，不每帧调用 View 的属性，不产生无障碍事件；否则 `uiautomator dump` 等不到空闲，模拟器测试读不到屏幕。
- **`@id/message`、`@id/binding`、`@id/maintenance`** 在各自淡出结束时变为 `GONE`；画面恢复的同一刻就开始淡出，视频不等动画。播放时提示层没有任何东西可见或在运行；唯一的例外是绑定成功的那句话，至少停留 3 秒。
- **模拟器测试的 `is_playing()`** 同时要求：画面没有被压暗、中间以外的多处在动、`message` 不可见。加载动画、倒计时和长按圆环必须留在屏幕中央 320×320 dp 以内；改动遮罩深度、提示的位置、这些 id 或测试片源 `testsrc2` 时，同步检查 `android/e2e/run.py`。
- **设置**：加载动画（默认月行）和文字版本（默认版）存在 `AppState`，由维护页的"显示"修改，立即生效；不认识的值按默认处理，不做成构建参数。长者版只覆盖 `strings_elder.xml` 中列出的句子，对应关系在 `Copy.kt`。
- **退出直播桌面**：只在本 app 不是默认桌面时显示，查询失败时按默认桌面处理；有序退出不计入崩溃次数。
- **手机页面的状态**带有 `kind`（`info` / `ok` / `fail`），页面据此区分样式；`step`、`busy`、`risk`、`text` 的含义不变，模拟器测试依赖它们。

实现中已经确定、修改时应保持的决定：

- **停用一个包不够**：据社区记录，在 Google TV Streamer 上只停用 `launcherx` 时 Home 会被 `setupwraith` 抢走，因此 README 要求依次停用 `audioproxy`、`setupwraith`、`launcherx`，恢复顺序相反。下方任务说明原文中的单条命令已被 README 的步骤取代。
- **停用原生桌面**：由人在菜单里确认后，app 才能停用原生桌面，绝不自动执行（用户已同意放宽下方原文的限制）。流程是"设为默认桌面"→ 手机扫码 → 填无线调试的配对码 → 在手机上确认。只连接本机 adbd；命令固定在 `HomeSwitch.kt`，失败时恢复本次的改动；配对密钥只在内存中，用完即丢；手机页面只监听家庭网络地址，路径随机，不经手任何密码。
- **凭据**：电视用 Android Keystore 中的设备密钥登录，没有密码输入。只有密钥丢失或永久失效时才新建（设备编号随之改变，需重新绑定），临时错误绝不新建。`ProvisionProvider` 受 `DUMP` 权限保护，只提供 `/status`（`state`、`device`、`check_code`），没有写入入口，不接受 Intent extras。
- **服务器地址**在构建时写入（`liveLauncher.origin`），是公网域名和端口，域名必须等于服务端的 `tls.server_name`。
- **旧密码**：1.3.0 及更早版本保存的地址和密码只读，在未绑定时继续用于播放，同时每 60 秒申请一次令牌，得到后切换。被撤销的电视也会因此改回旧密码。旧密码被 401 拒绝后自动显示绑定画面，闸门放行时再试一次旧密码。设备密钥 5 秒没有结果时先用旧密码播放。旧地址与内置地址不同、已经失效（连不上，或返回 4xx；5xx 只当作暂时故障）而内置服务器正常应答时，同样显示绑定画面，并约每 60 秒再试旧地址。以后的版本再删除这条退路。
- **绑定画面**无需按键自动出现，每 10 秒（15 分钟后每 60 秒）查询一次；申请令牌时的 401 不关闭 `AuthGate`。断网、服务端错误或设备密钥没有应答都不等于未绑定，只能按普通故障等待重试，此时不显示绑定画面。
- **接口约定**：核对码算法、签名文本和 `WWW-Authenticate: TVB-Device` 的错误值在 Go 与 Kotlin 两侧各实现一次，用同一组测试向量检查，修改时两侧同步，并兼容已安装的 app。
- **认证头**只发给配置的 scheme/host/port，禁止重定向；其他来源在连接前拒绝。
- **每种分辨率使用新的解码器**：有的解码器（已见于模拟器）声称能中途换尺寸，实际把小画面画在旧画面的左上角。`VideoRenderers` 因此禁止跨分辨率复用解码器，`QualityFade` 用最后一帧盖住切换过程并淡出。模拟器测试的 `quality` 套件检查这一点。
- **慢速网络**：缓冲不足一个分片时，Media3 不再换档，会停在过高的画质反复停顿。`StallWatch` 发现 90 秒内两次停顿、且带宽不够当前画质时重新加载，让播放器重新选档。连接检测间隔（`pingInterval`）为 30 秒：慢速时应答排在整个分片之后，设得太短会丢弃快下载完的分片。
- **401 至少等 60 秒、429 遵守 `Retry-After`**，Home、唤醒、网络恢复和看门狗都不能绕过。改动服务端 `auth.go` 的限流或 `Retry-After` 时，需同步检查 `android/.../network/AuthGate.kt`；改动 `device_auth.go` 时检查 `android/.../device/DeviceSession.kt`。
- **服务端重启后旧分片地址返回 403**（HMAC 密钥是进程随机值），客户端据此重新拉取主清单；改动 `/hls/asset` 的状态码会影响恢复。
- **音轨**：默认播放上游标为 `DEFAULT` 的音轨（与 `sync.go` 计算起播锚点所用的一致），维护页可切换并记住。TVB 两条音轨的真实名称尚未确认，不要写死"粤语"。
- **崩溃恢复**依赖系统重启 HOME 应用，不使用 `AlarmManager` 或守护进程；连续 3 次启动后在 90 秒内异常结束即进入安全模式（与能否播放无关，断网不算崩溃）。

以下为用户提供的任务说明，完整收录：

### 给 tvb-transfer agent 的任务说明：把 app 做成 Google TV 桌面（launcher）

#### 背景

- 目标设备：Google TV Streamer（Google TV / Android TV 系统）。
- 使用者：老人家。要求打开电视就能直接看，不需要认识 Google TV 主屏幕，也不会"迷路"。
- 决定：采用"方案 A"，让本 app 充当设备的桌面。开机、从休眠唤醒、按 Home 键，都回到本 app。
- 不采用的方案：保留原生桌面，靠 `BOOT_COMPLETED` 加前台服务把 app 拉到前台。原因是会先闪一下主屏幕，而且按 Home 键仍会跳出去。

#### 要做的改动

**1. Manifest：主 Activity 声明为 HOME**

```xml
<activity
    android:name=".MainActivity"
    android:launchMode="singleTask"
    android:exported="true">
    <intent-filter>
        <action android:name="android.intent.action.MAIN" />
        <category android:name="android.intent.category.LEANBACK_LAUNCHER" />
        <category android:name="android.intent.category.HOME" />
        <category android:name="android.intent.category.DEFAULT" />
    </intent-filter>
</activity>
```

Activity 名称按项目实际情况替换。如果项目不是原生 Android（例如 Flutter、React Native、WebView 壳），改的是它生成或托管的 `AndroidManifest.xml`，原理相同。

**2. 作为桌面时的行为**

- 首页按返回键不能退出 app（桌面没有"上一层"可退）。
- 启动或回到前台后，直接恢复上次的频道或内容并开始播放，不要停在菜单上。
- 收到新的 HOME intent 时（`onNewIntent`），回到首页或继续播放，不要重建 Activity、不要打断正在播放的内容。
- 遥控器只依赖方向键和确认键。其他按键按下后不能导致崩溃或进入无法返回的状态。

**3. 隐藏的维护入口**

桌面被替换后，使用者无法从主屏幕进入系统设置。请加一个不易误触的入口（例如在首页长按某个键若干秒，或按一组固定的方向键顺序），用来打开系统设置：

```kotlin
startActivity(Intent(android.provider.Settings.ACTION_SETTINGS))
```

用途是维护 Wi-Fi、查看系统更新等。

**4. 稳定性**

本 app 崩溃就等于设备没有桌面，所以：

- 加全局未捕获异常处理，崩溃后自动重启主 Activity。
- 播放失败、断网时显示大字提示并自动重试，不要弹出需要操作的对话框。

#### 设备端的设置（由人手动执行，不属于代码改动）

Google TV 不会弹出"选择默认桌面"的对话框，需要用 ADB 停用原生桌面，系统才会改用本 app：

```bash
adb shell pm disable-user --user 0 com.google.android.apps.tv.launcherx
```

恢复原生桌面：

```bash
adb shell pm enable com.google.android.apps.tv.launcherx
```

请把这两条命令写进项目的 README 或部署文档。（已写入 README"Google TV 桌面客户端（直播桌面）"一节；实际需要停用三个包，以 README 为准。）

#### 尚未验证、需要在真机上确认的事项

以下内容来自对 Android TV 的一般了解，没有在 Google TV Streamer 上实测：

1. 原生桌面的包名是否为 `com.google.android.apps.tv.launcherx`。可用 `adb shell pm list packages | grep launcher` 确认。
2. 停用原生桌面后，按 Home 键是否确实进入本 app，还是需要另外停用其他包。
3. 从休眠唤醒后，前台是否是本 app。
4. 系统更新后原生桌面是否会被重新启用。如果会，需要在部署文档里注明要重新执行命令。

#### 验收标准

- [ ] 冷启动（拔电再插电）后，无需任何操作即进入本 app 并开始播放。
- [ ] 遥控器电源键休眠再唤醒后，仍在本 app。
- [ ] 任何界面按 Home 键，回到本 app 首页或继续播放。
- [ ] 首页连续按返回键，不会退出。
- [ ] 隐藏入口可以打开系统设置，从设置按 Home 键能回到本 app。
- [ ] 人为制造一次崩溃后，app 自动重新启动。
- [ ] 部署文档里有停用和恢复原生桌面的 ADB 命令。

#### 注意

- 保持设备的 ADB 调试开启，这是 app 出问题时唯一的退路。
- 不要在代码里尝试自动停用原生桌面，普通 app 没有这个权限，由人通过 ADB 执行。（已放宽：由人在菜单里确认后可以执行，见上文"停用原生桌面"。）
