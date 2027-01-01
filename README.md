# TVB 新闻直播转发

Go 实现的 HTTPS/HLS 转发服务。官方接口、音视频清单、分片及密钥统一经过配置的 HTTP 代理。默认绑定 `0.0.0.0:18080`、代理 `http://127.0.0.1:7897`，支持 720p/1080p。内置默认画质为 720p；配置模板 `config.example.json` 使用 1080p。程序不编码、不解码、不转码。

默认启用 **HTTPS + 登录认证**：VLC 等播放器用独立的账号密码，[电视 app](#google-tv-桌面客户端直播桌面) 用扫码绑定，没有密码。第一次运行前必须在本机签发证书并创建账号或邀请电视；缺少证书，或两种登录方式都没有时拒绝启动，不会退回公开 HTTP。

## 独立发布包

正式版本在 [Releases](https://github.com/BitterOrange/tvb-transfer/releases) 页面下载，包含下列服务端压缩包、`SHA256SUMS.txt` 及其签名 `SHA256SUMS.txt.sig`。电视 app 不在其中，[另行获取](#2-安装并绑定)。从源码构建时，服务端文件输出到 `dist/`：

| 文件 | 平台 |
| --- | --- |
| `dist/tvb-transfer-windows-amd64.zip` | Windows x64 |
| `dist/tvb-transfer-linux-amd64.tar.gz` | Linux x86-64 |
| `dist/tvb-transfer-linux-arm64.tar.gz` | Linux ARM64 |
| `dist/SHA256SUMS.txt` | 程序和压缩包校验值 |

解压后程序与 `config.json` 位于同一目录。发布包中的 `config.json` 由仓库的 `config.example.json` 生成，首次使用由安装向导填写，也可以手动把 `tls.server_name` 改成自己的域名。Linux 包另含 `deploy/systemd/` 下的旧版续期 timer 模板。转发服务无需安装 Go、FFmpeg、lego 或额外 DLL，证书由程序自己签发和续期；以后[用一条命令升级](#升级)。最简单的安装方法是下面的[安装向导](#快速安装推荐)。手动安装时，完成[配置](#手动配置与账号)后可先在前台运行验证，再[安装为系统服务](#安装为系统服务)：

```powershell
.\tvb-transfer.exe
```

Linux 解压对应架构的包后运行 `./tvb-transfer`。压缩包中的程序权限为 `0755`，单独复制时如丢失权限可执行 `chmod +x tvb-transfer`。Linux 需要正常的系统根证书库（精简镜像可能需要安装 `ca-certificates`）。代理必须在运行程序的机器上可访问。

用 **VLC 3.0.24** 打开 `https://tvb.example.com:8443/hls/live.m3u8`，在播放器认证提示中输入账号密码。VLC 3.0.16 的旧分片下载器不能复用 Basic 登录凭据，会出现主清单正常但分片 401，需升级播放器。原 `/live.m3u8` 在 HTTPS 下自动跳转至该入口。应始终使用证书覆盖的域名，不要改成 IP 或旧域名。前台运行时日志只输出到控制台，按 `Ctrl+C` 退出；作为系统服务运行时，Windows 写入程序目录下的 `logs\tvb-transfer.log`，Linux 由 journald 收集。正式部署请安装为系统服务，无需保持终端登录；开发工具的受限账户可能无法接受外部设备连接。

## 快速安装（推荐）

准备好以下几项，再运行安装向导：

- 自己的域名，解析由阿里云 DNS 管理；以及专用 RAM 用户的 AccessKey，准备方法见 [CERTIFICATES.md](CERTIFICATES.md#准备专用-ram-凭据)。
- 一个能访问 TVB 的 HTTP 代理，默认 `http://127.0.0.1:7897`。
- 长期存放程序的目录，例如 `D:\tvb-transfer` 或 `/opt/tvb-transfer`。解压后把程序目录移到那里，安装后不要再移动。

Windows 用**管理员** PowerShell，在安装目录运行：

```powershell
.\tvb-transfer.exe setup
```

Linux（需要 systemd）。向导询问运行服务的用户时，默认的 `tvb` 是只用来运行服务的专用用户，建议采用：

```bash
sudo ./tvb-transfer setup
```

向导依次询问域名、端口、代理和画质，实际下载几个 TVB 分片来测试代理，然后签发证书、创建播放账号、安装并启动服务，最后在本机用真实域名登录并读取直播清单。Windows 会同时设置防火墙；Linux 会在需要时创建运行服务的用户，防火墙只给出提示。完成后按屏幕上的说明设置路由器端口转发，再用手机移动网络测试。

- **可以反复运行。** 中途退出或想修改设置，重新运行即可，已完成的步骤会跳过，原有设置作为默认值。
- **修改失败会恢复。** 已安装服务时，新设置在最后重启服务时才保存，要能正常运行才会保留，否则恢复原设置并重新启动。上一份配置保存为 `.config.json.bak`。
- **不改动其他软件。** 发现 Caddy 等旧服务时只提示。本项目旧的续期任务会先询问再删除。
- 密码和 AccessKey 只在终端输入，不显示，也不写入日志。
- 公网端口只用于显示播放地址，不保存，因此每次都会询问。

想自己逐步安装时，按下面几节操作。

## 手动配置与账号

从源码目录部署时，先复制配置模板（`config.json` 已加入 `.gitignore`，不会被提交；发布包已自带由模板生成的 `config.json`，可跳过复制）：

```powershell
Copy-Item config.example.json config.json   # Linux: cp config.example.json config.json
```

然后把 `config.json` 中 `tls.server_name` 改成自己的播放域名。证书脚本默认从这里读取域名，值仍为占位符 `tvb.example.com` 时会拒绝运行。

再按照 [CERTIFICATES.md](CERTIFICATES.md) 准备阿里云专用 RAM 凭据，然后运行一次：

```powershell
.\tvb-transfer.exe cert setup
```

按提示输入凭据、确认 Let's Encrypt 协议，程序随即签发证书。之后服务运行时每天自动检查两次并续期，不需要 lego、脚本或计划任务。DNS-01 不需要另外开放公网 80/443，原有 TCP 8443 → 18080 映射保持有效。

在本机交互终端创建播放账号（`viewer` 可换成自己的用户名）：

```powershell
.\tvb-transfer.exe users add viewer
.\tvb-transfer.exe
```

密码需要至少 12 个字符，在终端隐藏输入两次；不会作为命令参数或写入配置。Linux 使用 `./tvb-transfer users add viewer`。账号文件保存 Argon2id 哈希，不保存明文密码。以下管理操作无需停止服务：

```powershell
.\tvb-transfer.exe users list
.\tvb-transfer.exe users passwd viewer
.\tvb-transfer.exe users disable viewer
.\tvb-transfer.exe users enable viewer
```

自定义配置路径放在子命令前，例如 `tvb-transfer.exe users -config D:\tvb-transfer\config.json add viewer`。账号文件路径相对配置文件所在目录。账号变更约在下一次请求、距上次检查满 1 秒时生效；已下载到播放器的内容不会被收回。删除、损坏账号文件或停用所有账号会阻止后续的密码登录，不影响已绑定的电视。

主清单、子清单、分片、密钥、`/healthz` 和 `/stats` 均需要认证；旧入口只公开固定跳转。邀请过电视后，另外公开绑定页面 `/bind` 和电视登录用的 `/device/`。所有新播放资源统一在 `/hls/` 目录，便于 VLC 复用登录凭据。密码只在 HTTPS 中传输，参考 [HTTP Basic 标准](https://www.rfc-editor.org/rfc/rfc7617.html)。不要将密码写进播放 URL、播放列表或命令行；播放器需支持在后续 HLS 请求中复用凭据。本项目已用真实 libVLC 3.0.24、临时受信 CA 和合成 AES-128 HLS 验证 HTTP/1.1 与 HTTP/2：一次登录后主清单、子清单、密钥和分片均成功，测试媒体实际播放结束。该测试不等同于真实 TVB 双音画直播验证。

Argon2id 参数为 32 MiB、2 次迭代、1 路并行，每个账号独立随机盐。成功凭据闲置 24 小时后退出缓存（只存在内存中，服务重启即清空），持续播放或隔夜休眠后都无需重新计算密码；停用账号或改密码仍在约 1 秒内生效。每个来源 IP 每分钟最多允许 5 次失败，每分钟最多进行 30 次密码校验、最多 2 次同时校验，超过限制返回 429。**局域网和 30 天内登录成功过的 IP 使用单独的一份校验额度**，陌生人猜密码不会挤占它。IPv6 按 /64 网段合并计算。适用于少量个人观看账号；大规模公网使用需另行设计认证容量和流量防护。

妥善保护 `.users.json`、`.devices.json`、`.secrets/`、`.acme/`、`.certs/`。Linux 上这两个账号文件为 `0600`；Windows 上继承安装目录 ACL，应限制该目录的读取/写入权限，仅允许服务用户和管理员。发布包按明确文件列表构建，不包含账号和绑定记录、证书、私钥或本地 `config.json`；升级时保留这些本地文件及自己的配置。

## 安装为系统服务

[安装向导](#快速安装推荐)已经包含这一步。程序自带服务管理子命令，不再需要第三方服务封装工具：

```text
tvb-transfer service install|uninstall|start|stop|restart|status|print-unit [-config PATH] [-name tvb-transfer] [-user USER] [-no-start]
```

安装前先完成上面的证书签发、账号创建，并在前台运行确认可以播放。服务固定以 `<程序> -config <配置文件绝对路径>` 启动，`-config` 默认为程序旁的 `config.json`；`-name` 默认 `tvb-transfer`，同一台机器运行多份实例时才需要修改。`install` 默认注册后立即启动，`-no-start` 只注册不启动。

### Windows（Windows Server 2025 等）

在**管理员** PowerShell 中，于长期安装目录执行：

```powershell
Set-Location D:\tvb-transfer
.\tvb-transfer.exe service install
.\enable-public-access.ps1
.\tvb-transfer.exe service status
```

- 服务以 LocalSystem 运行，启动类型为“自动（延迟启动）”；异常退出后由服务恢复策略依次在 5 秒、10 秒、30 秒后自动重启。程序创建的 `.certs/`、`.secrets/`、`.acme/` 只允许当前用户、SYSTEM 和管理员访问，服务可直接读写。
- 日志写入程序目录的 `logs\tvb-transfer.log`，单个文件约 10 MiB 后轮转为 `tvb-transfer.1.log` … `tvb-transfer.3.log`。服务无法启动时也可在“事件查看器 → Windows 日志 → 应用程序”中查看来源为 `tvb-transfer` 的事件。
- `enable-public-access.ps1` 只放行 `config.json` 中 `listen_port` 的入站 TCP，且限定为本程序路径；`-ConfigPath` 可指定其他配置文件。
- 服务自己续期证书（见 [CERTIFICATES.md](CERTIFICATES.md#自动续期)），约 5 秒内自动加载，无需重启。
- 修改 `config.json` 后执行 `.\tvb-transfer.exe service restart`；增删账号、绑定或撤销电视、更新证书无需重启。

升级见[下文](#升级)。若更换安装目录，先在旧目录执行 `service uninstall`，把 `config.json`、`.users.json`、`.devices.json`、`.certs/`、`.secrets/`、`.acme/` 移到新目录，再重新执行上面的安装步骤（防火墙规则绑定程序路径，也需重新执行）。

卸载：`.\tvb-transfer.exe service uninstall`。

### Linux（systemd）

建议使用专用的非登录用户，安装目录归该用户所有：

```bash
sudo useradd --system --home-dir /opt/tvb-transfer --shell /usr/sbin/nologin tvb
sudo chown -R tvb: /opt/tvb-transfer
cd /opt/tvb-transfer
sudo -u tvb ./tvb-transfer users add viewer
sudo -u tvb ./tvb-transfer cert setup
sudo ./tvb-transfer service install -user tvb
journalctl -u tvb-transfer -f
```

- `service install` 生成 `/etc/systemd/system/tvb-transfer.service`（`Restart=on-failure`，只读系统目录，仅 config.json 所在目录可写），执行 `daemon-reload` 并 `enable --now`。`-user` 省略时使用 `$SUDO_USER`；以 root 运行需显式 `-user root`，不推荐。`sudo ./tvb-transfer service print-unit -user tvb` 可先预览生成的 unit，不改动系统。
- 日志由 journald 管理：`journalctl -u tvb-transfer`；状态：`sudo ./tvb-transfer service status`。
- 服务以 `tvb` 用户自己续期证书，见 [CERTIFICATES.md](CERTIFICATES.md#自动续期)。`cert` 命令必须用同一用户运行；用 root 运行会被拒绝，以免服务读不到新文件。
- 升级见[下文](#升级)。卸载：`sudo ./tvb-transfer service uninstall`。

### 升级

从 1.2.0 起，在安装目录运行一条命令即可。Windows 用管理员 PowerShell：

```powershell
.\tvb-transfer.exe update
```

Linux：

```bash
sudo ./tvb-transfer update
```

程序依次执行：

1. 通过 `config.json` 中的代理从 GitHub 下载最新版本，并核对数字签名和校验值，不符就停止。
2. 用新版本检查现有的配置、证书和账号，不通过就停止（服务本来就已不能播放时除外，例如证书已过期）。到这一步为止，正在播放的服务不受影响。
3. 停止服务、替换程序、启动服务，再确认它能持续应答。播放会中断几秒到十几秒，播放器会自行重连。
4. 新版本启动失败时，自动换回旧版本并重新启动。

配置、账号、证书和日志都不会改动，旧程序保留为 `tvb-transfer.old.exe`（Linux：`tvb-transfer.old`）。只更新程序本身，不更新安装目录中的脚本和文档。服务没有运行时只替换程序，不会启动它。

- `update -check` 只查看有没有新版本；`update -version 1.2.3` 安装指定版本，也可用于退回旧版本（1.2.0 之前的版本没有签名，不能这样安装）。服务名不是默认值时加 `-name`。
- 程序**不会自动升级**。服务每天查看一次最新版本号，有新版本时写一行日志，并显示在 `/stats` 的 `update_available` 中。
- 电视 app 不受影响，仍用 `adb install -r` 升级。从密码登录的 1.3.0 升级见[这里](#从-130-升级)。

**从 1.1.0 或更早版本升级**：旧版由 Caddy 或第三方服务封装工具运行的，请改按[下面的迁移步骤](#从-caddy--第三方服务封装迁移windows-server-2025)操作。用自带命令安装服务的，需要最后手动替换一次程序（不要复制发布包中的 `config.json`）：

```powershell
.\tvb-transfer.exe service stop
Copy-Item D:\新版解压目录\tvb-transfer.exe .\tvb-transfer.exe -Force
.\tvb-transfer.exe service start
```

Linux 用 `sudo install -o tvb -g tvb -m 0755 新版目录/tvb-transfer ./tvb-transfer` 替换，前后同样停止和启动服务。

替换后，两个系统都运行一次安装向导（Windows：`.\tvb-transfer.exe setup`，Linux：`sudo ./tvb-transfer setup`）。它沿用现有的配置、账号、凭据和证书，证书未到期时不会重新签发，最后询问是否删除旧的续期任务。

## 从旧版本迁移

### 本地数据目录改名

旧版本默认使用 `certs/` 与 `users.json`；新版本默认改为 `.certs/` 与 `.users.json`，与 `.secrets/`、`.acme/` 一样以点开头，便于与程序文件区分并统一排除在版本库和发布包之外。升级时二选一：

1. **改名（推荐）**：先停止服务，再在安装目录执行：

   ```powershell
   Rename-Item certs .certs
   Rename-Item users.json .users.json
   Remove-Item users.json.lock -ErrorAction SilentlyContinue
   ```

   Linux：`mv certs .certs && mv users.json .users.json && rm -f users.json.lock`。如旧 `config.json` 中显式写了 `certs/...` 或 `users.json`，同步改为新路径（或删去这些字段使用默认值）。改名会保留目录原有权限。

2. **保留旧路径**：在 `config.json` 中显式写 `"cert_file": "certs/fullchain.pem"`、`"key_file": "certs/privkey.pem"`、`"users_file": "users.json"`，程序会把续期的证书写到这些路径。

`.secrets/` 与 `.acme/` 位置未变，无需处理。

### 从 Caddy + 第三方服务封装迁移（Windows Server 2025）

旧部署由 Caddy 终止 HTTPS，并用第三方服务封装工具在后台运行程序。新版本由程序自身终止 TLS（证书自动续期并热加载）、作为原生 Windows 服务运行，Caddy 和封装工具都不再需要。

**用安装向导（推荐）**，在管理员 PowerShell 中操作：

1. 用 `Get-Service | Where-Object DisplayName -like '*tvb*'` 找到旧服务，`Stop-Service <旧服务名>`，再用封装工具自带的卸载命令或 `sc.exe delete <旧服务名>` 删除。从这时起播放会中断，直到第 4 步完成。
2. 从 Caddyfile 删除播放域名的站点块并 `caddy reload`；Caddy 只服务于本项目时，直接停止并删除 Caddy 服务。
3. 在原安装目录中用发布包里的 `tvb-transfer.exe` 和 `enable-public-access.ps1` 替换旧文件，不要复制发布包中的 `config.json`。旧版本使用 `certs/` 或 `users.json` 的，先按上一节处理。
4. 运行 `.\tvb-transfer.exe setup`。原来公网端口转发到 Caddy 的端口时，把“本机端口”填成那个端口，就不用改路由器。

**手动迁移**，按顺序操作（管理员 PowerShell）：

1. **准备证书与配置**：先确认 `config.json` 中 `tls.enabled`、`auth.enabled` 均为 `true`，`tls.server_name` 为播放域名，`listen_port` 为路由器/云平台转发到本机的端口；再按 [CERTIFICATES.md](CERTIFICATES.md) 运行 `cert setup`，最后用 `.\tvb-transfer.exe check` 检查。签发使用 DNS-01，可在 Caddy 仍在运行时完成。
2. **停止并删除旧封装服务**：用 `Get-Service | Where-Object DisplayName -like '*tvb*'` 找到旧服务名，`Stop-Service <旧服务名>`，再用封装工具自带的卸载命令或 `sc.exe delete <旧服务名>` 删除。新服务默认名为 `tvb-transfer`，若与旧服务同名，必须先删除旧服务，否则 `service install` 会拒绝。
3. **移除 Caddy 站点**：从 Caddyfile 删除该域名的站点块并 `caddy reload`；如 Caddy 只服务于本项目，直接停止并删除 Caddy 服务。避免 Caddy 继续为同一域名自动申请证书。
4. **释放端口**：`Get-NetTCPConnection -State Listen -LocalPort 18080` 应无输出（端口按 `listen_port` 替换）。若原来路由器把公网端口转发到 Caddy 监听的端口，把转发目标改为 `listen_port`，或把 `listen_port` 改成原端口。旧的 Caddy 防火墙规则可在确认无用后删除。
5. **安装服务与防火墙**：`.\tvb-transfer.exe service install`，`.\enable-public-access.ps1`。
6. **删除旧的续期任务**：以前用计划任务续期的，按 [CERTIFICATES.md](CERTIFICATES.md#从旧脚本切换) 删除。证书由服务自己续期。
7. **验证**：用手机移动网络访问 `https://<域名>:<公网端口>/healthz`，登录后应返回 `ok`；再用 VLC 打开 `/hls/live.m3u8`。

服务不信任 `X-Forwarded-Proto`，迁移后不要再把 Caddy 以明文 HTTP 反向代理的方式接到认证入口。

## 配置

无参数运行时，优先读取**可执行文件旁的 `config.json`**，其次读取当前工作目录文件（适用于 `go run .`）。缺少配置时使用内置默认值，仍强制 HTTPS 和认证；配置错误会报错。修改配置后需要重启程序；更新账号文件和证书文件自动生效。电视的绑定记录固定为配置文件旁的 `.devices.json`，没有配置项，由 `devices` 命令和绑定页面维护，不要手动编辑。

```json
{
  "listen_host": "0.0.0.0",
  "listen_port": 18080,
  "proxy": "http://127.0.0.1:7897",
  "page": "https://news.tvb.com/tc/live/C",
  "source": "",
  "quality": "720p",
  "max_bandwidth": 0,
  "live_delay": "30s",
  "cache_mb": 64,
  "timeout": "30s",
  "retries": 2,
  "connections": 6,
  "prefetch": 4,
  "tls": {
    "enabled": true,
    "server_name": "tvb.example.com",
    "cert_file": ".certs/fullchain.pem",
    "key_file": ".certs/privkey.pem"
  },
  "auth": {
    "enabled": true,
    "users_file": ".users.json"
  }
}
```

| 字段 | 含义 |
| --- | --- |
| `listen_host` / `listen_port` | 本机绑定地址和端口。`0.0.0.0` 接受 IPv4 网卡连接，`127.0.0.1` 仅本机，`::` 是 IPv6 通配地址；主机名必须解析到本机接口 |
| `proxy` | 所有上游请求使用的 HTTP/HTTPS 代理 |
| `quality` | `1080p`、`720p`、`auto`。固定档按实际分辨率选择；缺少目标时选择较低档，否则保留最低档 |
| `max_bandwidth` | `auto` 模式的码率上限，单位 bit/s，`0` 不限制；固定画质优先 |
| `live_delay` | 音视频共同起播目标的直播延迟，至少三个目标分片周期；`0s` 保留上游起播设置 |
| `cache_mb` | 完整对象缓存容量，单位 MiB |
| `timeout` | 单次共享下载总时限，包含等待和重试；10 秒（播放列表 6 秒）没有响应头或 5 秒没有新数据时，放弃该连接并重试 |
| `retries` | 临时网络故障及 408/429/5xx、不完整响应的重试次数，0–5。非 0 时，除 429 外，分片和密钥会持续重试约 12 秒，播放列表约 4 秒（播放器自己也会重试；`timeout` 较短时均不超过其 40%），用播放器缓冲掩盖短暂中断；0 表示不重试 |
| `connections` | 下载并发上限；设为 1 时需同时设 `prefetch: 0` |
| `prefetch` | 每份媒体清单末尾的分片预取数量，0 关闭，最大 16 |
| `page` / `source` | 默认从官方接口解析；非空 `source` 可以指定可访问的 HLS 地址，其有效期由提供方决定 |
| `tls.enabled` / `tls.server_name` | 启用入站 HTTPS；证书须覆盖指定主机名。最低 TLS 1.2 |
| `tls.cert_file` / `tls.key_file` | PEM 完整证书链与私钥文件，相对配置目录；约每 5 秒在新握手时检查更新，旧证书仍有效时可承受更新过程中的临时不匹配 |
| `tls.auto_renew` | 是否由服务自动续期，默认 `true`；没有运行过 `cert setup` 时不起作用 |
| `tls.dns_resolvers` | 签发证书时使用的 DNS 服务器，默认 `223.5.5.5:53`；多个用逗号分隔 |
| `auth.enabled` / `auth.users_file` | 启用账号认证与账号文件位置；认证要求同时开启 TLS |

`listen_host` 是本机绑定接口；播放域名填在 `tls.server_name`。先前上游抽样发现 1080p50（约 4.28 Mbps）及 720p50（约 2.75 Mbps），以当前 `-probe` 输出为准。1080p 更需要稳定带宽，持续卡顿时可改为 `720p`。

CLI 仍可覆盖文件配置：`-config <文件>`、`-listen 127.0.0.1:18081`、`-quality 720p`；全部选项见 `-h`。

## 音视频同步

实际分片检查确认视频 TS 不含音频，必须保留独立音轨。抽样中 AAC 首个 PTS 比 H.264 首个 PTS 晚约 42.7 毫秒，未发现 500 毫秒的编码时间戳偏差；这不能代替口型同步的主观判断。

音视频 CDN 清单有时会相差一个 8 秒分片。新版使用选定视频和默认音轨的 `PROGRAM-DATE-TIME`，为同一播放会话选取共同起播时刻，将其传递给各子清单，并使用 `PRECISE=YES`，避免分别从各自窗口末尾定位。缺少可靠时间锚点、列表嵌套或目标已离开可用窗口时保留原有媒体时间线，不生成独立偏移。分片及 PTS/DTS 保持原样。

该改动修正了起播同步隐患，尚不能保证消除所有 VLC 解码／音频输出延迟。更新后请重新打开地址对比。如仍稳定出现声音早于画面，可在 VLC“工具 → 轨道同步”试设正的音频延迟，例如 `+0.400s`，按口型微调。程序没有对所有客户端强行写入固定 500 毫秒补偿。参考 [VLC 官方说明](https://docs.videolan.me/vlc-user/desktop/3.0/en/basic/settings/adjustmentsandeffects.html)及 [HLS RFC 8216](https://www.rfc-editor.org/rfc/rfc8216.html)。

## 公网与防火墙

当前映射示例：`tvb.example.com:8443/TCP → 192.168.1.10:18080/TCP`。内网 IP 变化时需要更新映射，保持程序绑定 `0.0.0.0`。Windows 入站端口为 `18080`，公网 `8443` 由路由器／云平台放行；代理端口 `7897` 不需要对外开放。服务直接终止 TLS，不信任 `X-Forwarded-Proto`；不要把明文 HTTP 反向代理接到认证入口。

Windows 可在管理员 PowerShell 执行 `./enable-public-access.ps1`。脚本读取相邻配置（或 `-ConfigPath` 指定的配置）的 `listen_port`，只放行当前程序的该 TCP 端口；支持 `-LocalPort` 覆盖和 `-RemoteAddress` 限制来源。Linux 防火墙、云平台安全组按环境配置。

### 被扫描或攻击时

- 只接受使用 `tls.server_name` 域名的连接；直接访问 IP 的扫描器看不到证书和域名。局域网设备也必须使用域名。
- 每个公网 IP 最多 32 个连接、局域网 IP 最多 128 个，总数 512 个，另为局域网和登录过的 IP 预留 128 个。名额满时断开最早的未登录连接，不影响正在观看的连接，也不会为陌生 IP 断开局域网和登录过的 IP；新观众通常仍能连上，除非攻击者每秒新建数千个连接。关闭认证时无法区分观众，名额满后只拒绝新连接。
- 有异常时，日志每 5 分钟写一行 `rejected clients: ...` 汇总，包含次数和前 3 个来源 IP，不含账号和密码。日志含来源 IP，分享前请先遮盖。
- `rejected clients` 很多说明在被扫描；`relay request failed` 很多则说明从上游拉流有问题，应检查代理。
- 程序不能抵御占满带宽的流量攻击。只在局域网观看时，运行 `.\enable-public-access.ps1 -RemoteAddress LocalSubnet`；需要外网观看时，优先使用 WireGuard 等 VPN，不把端口开放到公网。

用手机移动网络访问 `https://tvb.example.com:8443/healthz`，浏览器登录后应返回 `ok`。未登录返回 401 属于正常保护行为；连接超时则仍应检查映射、防火墙和监听。原来的 `http://` 地址已不适用。

本机测试可用以下命令，只在终端提示时输入密码，不要把密码写在 `-u` 后面。`--resolve` 保留域名校验和 SNI，同时直接连接本机，避免公网回环限制：

```powershell
curl.exe --noproxy "*" --resolve tvb.example.com:18080:127.0.0.1 -u viewer https://tvb.example.com:18080/healthz
curl.exe --noproxy "*" -u viewer https://tvb.example.com:8443/healthz
```

## 诊断

```powershell
.\tvb-transfer.exe -probe -probe-segments 6
.\tvb-transfer.exe -probe -quality 720p -probe-segments 6
```

探测显示实际画质、视频分片下载耗时及媒体时长，并验证密钥／初始化资源；不进行完整音视频解码或长时间播放。`-probe` 不启动监听，允许在尚未创建账号和证书时诊断上游。持续下载速度不足时，缓存不能弥补带宽缺口。

- `/healthz`：本地进程健康，不代表上游可用。
- `/stats`：请求、重试、失败、缓存命中、字节数等累计指标，以及：
  - `last_success`、`last_error_at`、`last_error`：最近一次从上游下载成功、失败的时间（UTC）和原因。
  - `source`：官方接口的刷新状态。刷新失败时继续使用未过期的旧地址，15 秒后再试。
  - `rejected_clients`：`wrong_logins`（账号、密码、核对码或邀请码错误）、`rate_limited`（被限流）、`tls_failures`（握手失败，多为扫描）、`refused_connections`（因连接过多而断开）、`missing_logins`（未带凭据，或电视尚未绑定、令牌已失效；播放器首次请求时属于正常）。
  - `version`、`update_available`：正在运行的版本，以及可安装的新版本。
  - `certificate`：证书到期时间 `expires`、是否已设置自动续期 `auto_renew`、最近一次检查和续期的时间，以及失败原因 `last_error`。
- 清单短缓存、连接复用、有限预取及同一对象并发下载合并用于缓解网络波动。
- 缓存容量不是进程内存硬上限；还需计算下载中的对象和响应，单对象最大 32 MiB。
- 官方签名／Cookie 过期时自动刷新；上游清单顺序或结构改变后可能需要重新打开播放地址。

如果 VLC 登录后无画面，先用浏览器验证 `/healthz` 登录后返回 `ok`，再确认 `/hls/live.m3u8` 能下载以 `#EXTM3U` 开头的清单。播放器日志若显示分片 `/hls/asset?...` 返回 **401 Unauthorized**，随后出现 `Failed to create demuxer`，应先排查分片认证。VLC 3.0.16 的默认 HLS 下载器只生成 Cookie 等请求头，不读取凭据库发送 Basic Authorization；其 401 报错与该故障一致，参考 [该版本官方实现](https://github.com/videolan/vlc/blob/3.0.16/modules/demux/adaptive/http/HTTPConnection.cpp#L397-L435)。退出旧播放器后安装 [官方 VLC 3.0.24 Windows x64](https://get.videolan.org/vlc/last/win64/vlc-3.0.24-win64.exe)，重新打开原地址登录。统一 `/hls/` 路径只能帮助支持凭据复用的播放器，不能补足旧版下载器缺失的认证功能。

TVB 密钥地址 `https://ads.cdn.tvb.com/newskeys/live.key` 的部分后端只接受旧 RSA TLS 套件。程序仅对该 HTTPS 地址兼容 `TLS_RSA_WITH_AES_128_CBC_SHA`，最低 TLS 1.2，保持证书验证；其他地址使用常规 TLS 设置。旧套件不具备前向保密性，不修改系统 TLS 配置。

## Google TV 桌面客户端（直播桌面）

`android/` 是给 Google TV Streamer 用的桌面（launcher）app"直播桌面 Live Launcher"：开机、唤醒或按 Home 键都直接播放 `https://<域名>:<端口>/hls/live.m3u8`，适合给不熟悉电视系统的老人使用。构建和签名见 [android/README.md](android/README.md)，需求与验收标准见 [AGENTS.md](AGENTS.md#6-google-tv-桌面launcher客户端)。

> **状态：代码已实现，尚未在真实的 Google TV Streamer 上验收。** 交给使用者之前，请先完成本节末尾的真机检查。
>
> 已在 Android 14 的 Google TV 模拟器上用本仓库的服务端和合成测试流验证：扫码绑定和撤销、播放、停用 `launcherx` 后接管 Home、用手机停用和恢复原生桌面、崩溃后自动重启、返回键不退出、隐藏维护页、清晰度切换、断电冷启动、断网和服务端重启后恢复、休眠唤醒、覆盖安装、连续播放。模拟器没有 `setupwraith`，也不能验证硬件解码、音画同步、真实遥控器和真实信号下的长时间播放。
>
> 现在的界面（加载动画、两栏维护页、新的手机页面）也已在模拟器上通过同样的五组测试，还没有在真机上运行过。

### 部署前必读

Google TV 不会弹出"选择默认桌面"的对话框，必须停用原生桌面才会改用本 app。app 不会自动停用，只在有人配对并确认后执行：可以在电视菜单里用手机完成（见下），也可以用电脑执行 ADB 命令（第 1 步和第 4 步）。根据[社区在 Google TV Streamer 上的记录](https://github.com/Gathin23/cleanyourtv/blob/main/examples/google-tv-streamer-4k-kirkwood/debloat.txt)（Android 14，固件 UTTK.260317.003；本项目尚未实测）：

- **不要只停用 `launcherx`。** Home 会被开机向导 `setupwraith` 抢走，可能导致系统反复崩溃。需要停用下面三个包。
- 停用后，重启过的设备不能投屏，也不能用 Google Home 控制；Nest 音箱不能再作电视音箱；能否继续收到系统更新未知。
- 停用 `setupwraith` 可能删除首次开机时保存的 Wi-Fi，无线 ADB 会同时断开。
- 请始终保持 ADB 调试开启，但它不是万无一失的退路：无线调试在重启后通常会关闭，而且只在 Wi-Fi 下可用。

### 不用电脑：在电视菜单里设为默认桌面

装好 app、绑定电视并确认能正常播放之后，用一部与电视在同一家庭网络的手机就能完成，代替下面的第 1 步和第 4 步：

1. 打开隐藏维护页（按键见"使用与维护"；还没有绑定时，直接按确认键），选择"设为默认桌面"，用手机扫描二维码。
2. 按"打开开发者选项"，打开"无线调试"，再选择"使用配对码配对设备"。没有"开发者选项"时，先按"打开'关于'"，在"Android TV 操作系统版本号"上连按 7 次确认键。
3. 不要关闭电视上的配对窗口，把 6 位配对码填到手机页面，IP 和端口会自动找到。
4. 在手机上按"停用原来的桌面，改用直播桌面"，再按"确定"。显示绿色的"完成"后按遥控器的 Home 键，应当直接播放。

手机页面显示电视当前的状态，橙色边框表示出错，按其中的说明重做即可。

以后用同样的步骤可以"恢复原来的桌面"。说明：

- "无线调试"要求电视连接 Wi-Fi。只接网线时，打开后会自动关闭。
- app 按正确顺序停用上述三个包并逐个核对，中途失败会恢复原状。如果 Wi-Fi 是开机向导保存的，会先停下来提醒。
- 二维码指向电视上的临时网页，只能在家庭网络中访问，地址随机，离开该页面后约一分钟内关闭，最长 15 分钟。请不要把地址发给别人。
- 每次使用新的配对密钥，只存在内存中，用完即丢。"无线调试"的"已配对的设备"里会留下一条 `live-launcher` 记录，可以删除。
- 手机页面上还有停用和恢复的命令，可以复制到电脑使用。
- 这个功能只在模拟器上验证过，第一次在真机上使用时，请准备好能连接 ADB 的电脑。第 3 步"关闭无操作自动休眠"仍需另外设置。

### 1. 连接 ADB，并确认重启后还能连上

在电视的"设置 → 系统 → 关于"连按"Android TV 操作系统版本号"开启开发者选项，再打开"无线调试"，选择"使用配对码配对设备"。配对端口和连接端口不同，重启后也会变化。

```bash
adb pair 192.168.1.20:配对端口
```

```bash
adb connect 192.168.1.20:连接端口
```

关闭 ADB 授权的 7 天过期：

```bash
adb shell settings put global adb_allowed_connection_time 0
```

**什么都还没停用时，先拔电重启一次，确认能重新连上 ADB。做不到就不要继续。**

检查当前 Wi-Fi 是谁保存的。结果若含 `setupwraith`，先在电视上"忘记"该网络，再从"设置 → 网络"重新加入：

```bash
adb shell "dumpsys wifi | grep -o 'cname=[^ ]*' | sort -u"
```

### 2. 安装并绑定

`live-launcher.apk` 在每次发版的运行页面下载，见[持续集成与发版](#持续集成与发版)。它只连接构建时写入的服务器，因此别人的服务器要[自己构建](android/README.md#构建)，文件名是 `app-release.apk`。

安装时看着电视屏幕，Play 保护机制可能弹窗等待确认。以后升级也用同一条命令，必须使用同一签名：

```bash
adb install -r live-launcher.apk
```

```bash
adb shell am start -n io.github.bitterorange.livelauncher/.MainActivity
```

没有绑定的电视会自动显示二维码、六位核对码和"请联系家人"，不用按任何键。电视用自己生成的密钥登录，没有密码需要输入或保管。

**在服务器上生成邀请码**。在安装目录运行，`mum` 换成这台电视的名字。它只用来区分电视，不需要先用 `users add` 建立：

```powershell
.\tvb-transfer.exe devices invite mum
```

邀请码只显示这一次，24 小时内有效，只能用一次；`devices invite -ttl 72h mum` 可改有效期（最长 `720h`），选项要写在名字前面。Linux 用服务用户运行：`sudo -u tvb ./tvb-transfer devices invite mum`，下文的 `devices` 命令相同。

**绑定**，二选一：

- **扫码**：用手机扫电视上的二维码，填写电视上的核对码和邀请码（邀请码会自动变成大写并加上横杠）。只有自己正看着这台电视时才这样做。填错时页面上方会说明原因，邀请码仍然有效；这个名字已经绑定了另一台电视时，会先要求确认更换。
- **远程**：家人把电视画面拍照发给你，你扫照片中的二维码，复制网页底部的设备编号，然后在服务器上运行下面的命令。不需要邀请码，但要确认它显示的核对码与照片一致：

  ```powershell
  .\tvb-transfer.exe devices add mum 设备编号
  ```

电视约 10 秒内显示"绑定好了，马上开始播放"并开始播放；绑定画面已显示超过 15 分钟时，最多等 1 分钟。

第一次运行 `devices invite` 或 `devices add` 后，服务端才开启绑定功能（约 1 秒生效，无需重启）；在此之前扫码只会看到登录框。

连着 ADB 时也可以直接读取设备编号和核对码；绑定并开始播放后，`state` 为 `bound`：

```bash
adb shell content query --uri content://io.github.bitterorange.livelauncher.provision/status
```

确认音画正常后结束试播：

```bash
adb shell am force-stop io.github.bitterorange.livelauncher
```

### 3. 关闭"无操作自动休眠"

系统可能在几小时没有按键后强制休眠，即使正在播放，app 无法阻止。在"设置 → 系统 → 电源和能耗"中把"观看时"设为"永不"，或执行：

```bash
adb shell settings put secure attentive_timeout -1
```

打开一次电视设置并重启后再查一遍，确认没有被改回：

```bash
adb shell settings get secure attentive_timeout
```

代价是忘记关电视时它会一直开着。电视机自身的自动关机也要一并检查。

### 4. 停用原生桌面

**逐条执行，每条确认成功后再执行下一条，不要整段粘贴。**

```bash
adb shell pm disable-user --user 0 com.google.android.audioproxy
```

```bash
adb shell pm disable-user --user 0 com.google.android.tungsten.setupwraith
```

此时确认网络和 ADB 仍然正常，并且下面的输出同时包含以上两个包，再继续：

```bash
adb shell pm list packages -d
```

```bash
adb shell pm disable-user --user 0 com.google.android.apps.tv.launcherx
```

按遥控器的 Home 键，确认前台是 `io.github.bitterorange.livelauncher`：

```bash
adb shell "dumpsys activity activities | grep mFocusedApp"
```

> **危险状态：`setupwraith` 启用而 `launcherx` 停用。** 此时不要重启。如果前台出现 `setupwraith` 的 `RecoveryActivity`，或设备反复重启，立即执行 `adb shell pm enable com.google.android.apps.tv.launcherx`。

### 恢复原生桌面

顺序与停用相反：

```bash
adb shell pm enable com.google.android.apps.tv.launcherx
```

```bash
adb shell pm enable com.google.android.tungsten.setupwraith
```

```bash
adb shell pm enable com.google.android.audioproxy
```

- **卸载本 app 或更换签名之前，必须先恢复原生桌面**，否则设备没有桌面可用。
- **系统更新之后**用 `adb shell pm list packages -d` 检查三个包。如有被重新启用的，按第 4 步的顺序重新执行；重做后若 Home 是空白，执行 `adb shell cmd package clear-package-preferred-activities io.github.bitterorange.livelauncher` 再按 Home。

### 更换和撤销电视

一个名字对应一台电视。绑定没有到期时间，撤销前一直有效。以下命令约 1 秒生效，无需重启：

| 要做的事 | 命令 |
| --- | --- |
| 查看已绑定的电视和未使用的邀请 | `devices list` |
| 换成另一台电视 | `devices invite mum`，扫码后在手机上确认更换；或 `devices add -replace mum 设备编号` |
| 撤销电视和未使用的邀请 | `devices revoke mum` |

- 被更换或撤销的电视播完已缓冲的内容后，会重新显示绑定画面。**如果它是从 1.3.0 升级来的，会改用保存的旧密码继续播放**，需要同时停用那个密码账号；停用后它会显示绑定画面。
- 卸载重装、清除 app 数据或恢复出厂设置后，电视的设备编号会改变，按"换成另一台电视"处理。

### 从 1.3.0 升级

1. **先升级服务端**（`tvb-transfer update`）。现有账号和正在使用的电视不受影响。
2. 再用 `adb install -r` 升级电视 app。绑定之前，它继续用保存的地址和密码播放。
3. 在电视的隐藏维护页打开"绑定电视"，按[上面的方法](#2-安装并绑定)绑定。这个页面开着时，约 10 秒内会显示"✓ 绑定成功"；已经离开页面的，约 1 分钟内在画面上提示。之后改用绑定登录，画面会重新加载一次。旧密码留在电视上作为退路，平时不再使用。

### 停用密码登录

VLC、mpv 和浏览器仍然需要密码账号。如果只用电视 app 观看，先用 `devices list` 确认每台电视都已绑定，再逐个停用账号：

```powershell
.\tvb-transfer.exe users disable viewer
```

全部停用后只有已绑定的电视能登录：

- VLC、mpv 不能播放，也不能再用浏览器查看 `/healthz` 和 `/stats`；`/healthz` 返回 401 就说明服务在运行。
- 漏掉的旧电视，已升级 app 的会自动显示绑定画面；仍是 1.3.0 的会显示"账号需要检查"，升级 app 后再绑定。
- **1.3.0 及更早的服务端没有可用的密码账号就不能启动**，`update -version` 也会拒绝退回。需要退回时，先运行 `users enable viewer`。

### 使用与维护

- 正常使用不需要任何操作，播放时画面上什么都不叠加。断网、服务器重启等情况会显示大字提示并自动恢复。
- **观看的人会看到什么**：
  - 刚开机时显示标记、加载动画和"正在启动，请稍等…"，有画面后自动淡出。
  - 画面卡住 1.5 秒后先变暗并出现加载动画，4 秒后才出字；大多数短卡顿看不到任何文字。
  - 断网或服务器没有信号时，说明原因并倒数"× 秒后自动重试"。1 到 2 分钟内，停住的旧画面逐渐隐去；提示超过 10 分钟后，说明文字变暗，位置偶尔移动一点，防止屏幕留下残影。
  - 出现"请联系家人"时不再转圈，因为等待没有用，需要有人处理。
- **显示**：维护页的"显示"可以选择加载动画（月行、潮线、盈亏，或随机：每次换一种）和文本风格（默认、长者），各是一行选项：左右键移动，上下键换行，按确认键选中。右边的"预览"立即显示效果，选择后一直保留。"长者"把"服务器、重试、绑定"等词换成日常说法，例如"服务器暂时没有信号"变为"节目信号暂时断了"；维护页本身的文字不变。下文引用的提示都是默认版。
- **隐藏维护页**：在播放画面依次按 **上 上 下 下 左 右 左 右**（8 秒内），再**按住确认键 3 秒**。可打开系统设置、绑定电视、设为默认桌面、切换音轨、选择加载动画和文本风格、查看诊断信息。断网、没有绑定或播放器出错时同样可用；60 秒无操作自动返回（绑定电视页为 10 分钟，设为默认桌面页为 15 分钟）。
- **退出和关机**：还没有设为默认桌面时，维护页最后一项是"退出直播桌面"，按下后回到原来的桌面并停止播放。设为默认桌面之后没有这一项，按遥控器电源键让电视休眠即可。
- ADB 断开时，从维护页进入"系统设置 → 系统 → 开发者选项 → 无线调试"重新打开。
- 旧密码的账号被停用或改密后，还没有绑定的电视会自动显示绑定画面；完成绑定，或恢复这个账号后，会自动播放。为避免触发服务端限流，app 至少隔 60 秒才再试一次旧密码。
- 提示"正在恢复，请稍等"且一直不消失时，是电视暂时读不到自己的密钥，不需要重新绑定；先拔电重启。
- 连续 3 次刚启动就异常退出时，app 会进入安全模式：只显示大字，60 秒后自动再试。

### 真机检查

| # | 检查 | 通过条件 |
| --- | --- | --- |
| 1 | 拔电 30 秒再插，做两次 | 无需操作即开始播放 |
| 2 | 遥控器休眠超过 1 分钟再唤醒；再过一夜试一次 | 仍在本 app，回到直播 |
| 3 | 在播放、错误提示、维护页、系统设置中按 Home，再试按住 1–2 秒 | 都回到播放；`dumpsys activity activities` 中只有一个 `MainActivity` |
| 4 | 首页连按 20 次返回键 | 不退出、不中断 |
| 5 | 正常、断网、未绑定时各打开一次维护页，进入系统设置再按 Home | 都能打开并返回 |
| 6 | `adb shell am crash io.github.bitterorange.livelauncher` | 自动重新启动并播放 |
| 7 | 按上文恢复原生桌面，再重新停用 | 命令全部有效 |
| 8 | `adb shell pm list packages \| grep -E 'launcherx\|setupwraith\|audioproxy'` | 三个包名与上文一致 |
| 9 | 停用后按遥控器 Home，查看 `mFocusedApp` | 是本 app |
| 10 | 唤醒后查看 `mFocusedApp` | 是本 app |
| 11 | 系统更新后执行 `adb shell pm list packages -d` | 记录是否被重新启用 |
| 12 | 连续播放 4 小时以上；断网 20 分钟再恢复；重启服务端 | 全程无需按键即可恢复 |
| 13 | 打开"设置 → 显示和声音" | 不崩溃，设置没有被重置 |
| 14 | 在电视菜单里用手机恢复原生桌面，再重新停用 | 手机页面显示"完成"，Home 进入相应的桌面 |
| 15 | 按 Netflix、YouTube、星标、语音键，再按 Home | 能回到播放 |
| 16 | 在维护页切换两条音轨 | 声音正确、口型同步，重启后仍保持选择 |
| 17 | 新装 app 后用手机扫码绑定，再拔电重启 | 不按键就显示绑定画面；绑定后自动播放，重启后仍是已绑定 |
| 18 | `devices revoke`，再用照片中的设备编号执行 `devices add` | 先显示绑定画面，核对码不变；添加后自动播放 |
| 19 | 从 1.3.0 覆盖升级，播放一会儿再绑定 | 升级后继续播放；绑定后 `state` 变为 `bound`，画面只重新加载一次 |
| 20 | 绑定后连续播放 2 小时以上 | 更新登录令牌时画面和声音不中断 |
| 21 | 拔电重启时看着屏幕；播放中断网，等提示出现，再恢复 | 启动图标平滑变成加载动画，没有白屏或跳动；旧画面先变暗再出字，恢复后提示完全消失，加载动画不卡顿 |
| 22 | 在"显示"页依次选择四种加载动画和两种文本风格，再断网看一次实际效果 | 预览和实际提示都随之改变，重启后仍保持选择；坐在平时的位置能看清最小的字 |
| 23 | 用遥控器走遍维护页的每一页；输入按键顺序后按住确认键不到 3 秒就松开 | 始终看得出焦点在哪里；松开后小圆环消失，维护页没有打开 |
| 24 | 在原生桌面上查看本 app 的横幅 | 能看到标记和"直播桌面" |

## 从源码构建

需要 Go 1.26 或更新版本；密码哈希和隐藏输入使用官方 `golang.org/x/crypto`、`x/term` 及 `x/sys`，证书签发使用 lego v5，版本固定在 `go.mod` / `go.sum`，编译进二进制。首次构建需要下载这些模块。第三方许可见 `THIRD_PARTY_NOTICES.txt`；更换或升级依赖后运行 `go run ./tools/notices` 重新生成，否则打包会失败。

```powershell
Copy-Item config.example.json config.json   # 首次：本地配置，不提交
go test ./...
go vet ./...
go build -trimpath -ldflags="-s -w" -o tvb-transfer.exe .
.\build-release.ps1
```

Windows 也可使用 `run.ps1` 构建并运行（服务正在运行时会提示先停止）。跨平台发布命令为 `go run ./tools/release`，固定 `CGO_ENABLED=0`，输出到 `dist`；加 `-version 1.2.3` 写入版本号，省略时为开发版 `dev`；打包时把 `config.example.json` 作为 `config.json` 放入压缩包，从不读取本地 `config.json`。工具检查 PE／ELF 架构、Linux 无动态解释器依赖以及压缩包执行权限。在 Windows 上完成交叉编译不等于已在真实 Linux 环境执行验证。

## 持续集成与发版

任务名统一用英文，格式为 `Target · Task`，例如 `TV App · Build`。

- **[CI](.github/workflows/ci.yml)**：每个 PR 和合并到 `main` 后运行。服务端做格式与静态检查，在 Linux x64、Linux ARM64、Windows x64 上测试，并打包三个平台；还会在这些一次性机器上安装真实的系统服务，测试升级和失败回退；TV app 做单元测试、Lint 和构建。服务端压缩包可在运行页面下载，保留 14 天。
- **[模拟器测试](.github/workflows/emulator.yml)**：在带硬件加速的 Google TV 模拟器（Android 14）上测试 TV app 的桌面接管、断电冷启动、断网和服务端重启后的恢复、扫码绑定和撤销、加载动画和维护页的"显示"设置、清晰度切换、经无线调试停用和恢复原生桌面，以及连续播放。耗时较长，不影响合并；在 **Actions → Emulator Test → Run workflow** 手动运行，可选择只跑一组，可填写连续播放的分钟数。它不能代替真机检查。
- **[发版](.github/workflows/release.yml)**：在 `main` 上手动运行并填写版本号。流程会重新运行全部检查；你在运行页面批准后，用同一把密钥签名 TV app 和校验值列表（`tvb-transfer update` 据此验证下载），再创建 `v1.2.3` 形式的标签，并把服务端发布到 Release。版本号必须大于已有版本。**标签由流程创建，不要手动推送**；中途失败不会留下标签，修好后可用同一版本号重来。

首次发版前先配置签名密钥、服务器地址和压缩包密码，见 [android/README.md](android/README.md#由-github-自动签名)；缺少任何一项时发版会失败。

**TV app 不公开发布**，因为里面有你的服务器地址。在这次发版的运行页面底部的 **Artifacts** 下载 `live-launcher`，保留 14 天。解压得到 `live-launcher-1.2.3.7z`，再用 [7-Zip](https://www.7-zip.org/) 和 `LIVE_LAUNCHER_APK_PASSWORD` 的密码打开，里面是 `live-launcher.apk`。请自己保存一份；过期后只能重新发版或在本地构建。

在仓库的 **Actions → Release → Run workflow** 选择 `main`，填写版本号（例如 `1.2.3`）后运行。也可以用 GitHub CLI：

```bash
gh workflow run release.yml --ref main -f version=1.2.3
```

**分支保护**：规则保存在 [`.github/rulesets/main.json`](.github/rulesets/main.json)。等 CI 文件合并到 `main` 后，在 **Settings → Rules → Rulesets → New ruleset → Import a ruleset** 导入后生效。启用后 `main` 只能通过 PR 修改，必须通过全部 CI 检查并解决所有评论，禁止强推和删除。不要求他人审批，对管理员同样生效。

## 许可

本项目以 [MIT 许可](LICENSE) 发布。依赖的第三方组件许可见 `THIRD_PARTY_NOTICES.txt`。本项目仅转发上游公开直播流，不授予任何节目内容的权利；使用者需自行遵守内容提供方的条款及当地法律。
