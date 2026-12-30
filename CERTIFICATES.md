# Let's Encrypt 证书与自动续期

本项目使用 **lego v5 + 阿里云 DNS-01** 签发证书。lego 是 Windows/Linux 原生程序；转发服务自身仍是独立二进制文件。证书签发和播放服务使用不同进程，播放期间不需要保持 lego 运行。

下文以占位域名 `tvb.example.com`、公网端口 `8443` 为例，按实际部署替换。播放地址为 `https://tvb.example.com:8443/hls/live.m3u8`，公网 TCP `8443` 继续映射到本机 TCP `18080`。DNS-01 通过 `_acme-challenge.tvb.example.com` 的 TXT 记录验证域名，无需额外开放公网 80/443；`tvb` 原有的 CNAME 可以保留。签发服务器需要能向外访问 ACME/阿里云 HTTPS API，以及 DNS 服务器。参见 [Let's Encrypt 验证方式](https://letsencrypt.org/docs/challenge-types/)。

## 准备 lego 与专用 RAM 凭据

1. 从 [lego 官方 Releases](https://github.com/go-acme/lego/releases) 下载对应系统/架构的 **v5** 二进制文件，核对官方校验值后解压。可放在程序目录中，也可加入 PATH。下面 Windows 示例假定 `lego.exe` 放在程序目录中。
2. 在阿里云为续期创建专用 RAM 用户及 AccessKey，只启用所需的 API 访问。不要使用主账号 AccessKey。
3. 创建下面的自定义权限策略，将 `YOUR_ALIBABA_CLOUD_ACCOUNT_ID` 替换为域名所属阿里云主账号 ID（不是 RAM 用户 UID）。
4. 在 RAM 控制台的“身份管理 → 用户”找到这组 AccessKey 所属用户，为其“新增授权”，选择上面的自定义策略，资源范围选择**账号级别**。仅创建策略不会自动授权；`DescribeDomains` 不支持资源组范围的授权，而记录操作仍由策略中的域名 ARN 限制。
5. 如果修改了已有策略，确认包含这些权限的版本已“设置为当前版本”。参考 [为 RAM 用户授权](https://help.aliyun.com/zh/ram/user-guide/grant-permissions-to-the-ram-user)、[管理策略版本](https://help.aliyun.com/zh/ram/manage-custom-policy-versions)。

```json
{
  "Version": "1",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["alidns:DescribeDomains"],
      "Resource": "*"
    },
    {
      "Effect": "Allow",
      "Action": [
        "alidns:DescribeDomainRecords",
        "alidns:AddDomainRecord",
        "alidns:DeleteDomainRecord"
      ],
      "Resource": "acs:alidns:*:YOUR_ALIBABA_CLOUD_ACCOUNT_ID:domain/example.com"
    }
  ]
}
```

上述操作依据 [lego v5 的 AliDNS 实现](https://github.com/go-acme/lego/blob/v5.5.2/providers/dns/alidns/alidns.go)。列出域名的 `DescribeDomains` 必须使用 `Resource: "*"`；记录查询和增删限制在 `example.com`。这是域名级权限，仍能修改该域名下的其他记录，并非仅能改一条 TXT。进一步隔离需将 ACME 验证名称委派到独立 DNS 区域，再调整策略；不要仅把策略中的域名替换成未独立托管的子域名。参见阿里云 [自定义权限说明](https://help.aliyun.com/en/dns/alibaba-cloud-dns-custom-permission-policy-reference-dns)、[DescribeDomains](https://help.aliyun.com/en/dns/api-alidns-2015-01-09-describedomains)、[DescribeDomainRecords](https://help.aliyun.com/en/dns/api-alidns-2015-01-09-describedomainrecords)。

## Windows 首次部署

在程序的长期安装目录中打开自己的正常 PowerShell 终端。脚本不需要管理员权限；之后的续期计划任务也以同一 Windows 用户运行。

脚本默认从同目录 `config.json` 的 `tls.server_name` 读取要签发的域名，因此先按主 README 从 `config.example.json` 复制出 `config.json` 并填入真实域名；该值缺失或仍为 `tvb.example.com` 时脚本会报错退出。也可用 `-Domain` 显式指定，或用 `-ConfigPath` 指向其他配置文件。

```powershell
Set-Location D:\tvb-transfer
.\issue-renew-cert.ps1 -Mode setup
```

按提示在本机输入专用 AccessKey ID 和 Secret；输入隐藏，也不会进入命令历史。脚本保存到 `.secrets/alicloud-access-key`、`.secrets/alicloud-secret-key`，并限制目录 ACL 为当前用户、SYSTEM 和本机管理员。文件内容是明文凭据，目录权限负责保护它。不要把这两个文件、`.acme/` 或私钥发到聊天或加入发布包。轮换密钥时使用 `-Mode setup -ReplaceCredentials`，成功续期后再停用旧 AccessKey。

阅读 [Let's Encrypt 当前订户协议](https://letsencrypt.org/repository/)；同意后才执行带 `-AcceptTOS` 的命令：

```powershell
.\issue-renew-cert.ps1 -Mode issue -LegoPath .\lego.exe -AcceptTOS
```

可加 `-Email '你的邮箱'` 作为 ACME 联系信息；邮箱只在本机提供，不是播放账号。脚本使用固定 ACME 账号标识 `tvb-transfer`，日后续期不必再传邮箱。运行以下命令检查文件：

```powershell
.\tvb-transfer.exe tls-check -cert .\.certs\fullchain.pem -key .\.certs\privkey.pem -server-name tvb.example.com
```

确认 `config.json` 中已启用 TLS，证书路径相对配置文件所在目录（证书脚本读取同一个 `server_name`）：

```json
"tls": {
  "enabled": true,
  "cert_file": ".certs/fullchain.pem",
  "key_file": ".certs/privkey.pem",
  "server_name": "tvb.example.com"
}
```

同时按主 README 创建本地播放账号并启用认证，再启动服务。不要把 `listen_host` 改成公网域名：它仍应为 `0.0.0.0` 或真实本地接口地址。TLS 启用后使用 **https** 播放；旧的 `http://...:8443` 地址不再适用。

## Linux 首次部署

以运行转发程序的专用用户操作（例如 `sudo -u tvb bash ./issue-renew-cert.sh ...`）。需要 Bash 和 `flock`（通常由 util-linux 提供）；无需 Go、Python、OpenSSL 或 certbot，有 `jq` 时用它解析配置。域名同样默认取自 `config.json` 的 `tls.server_name`（`--config`、`--domain` 可覆盖）。安装对应架构的 lego v5 后，在安装目录执行：

```bash
cd /opt/tvb-transfer
bash ./issue-renew-cert.sh --mode setup
# 阅读并同意上述 Let's Encrypt 协议后：
bash ./issue-renew-cert.sh --mode issue --lego /opt/tvb-transfer/lego --accept-tos
./tvb-transfer tls-check -cert .certs/fullchain.pem -key .certs/privkey.pem -server-name tvb.example.com
```

脚本创建的私密目录权限为 `0700`，凭据和部署的 PEM 文件为 `0600`。同样修改上面的 TLS 配置。证书任务每次运行都会把 `.certs/`、`.acme/`、`.secrets/` 重置为 `0700`，并以 `0600` 的新文件替换 PEM，管理员额外添加的组权限或 ACL 会丢失。因此续期任务必须与转发服务使用同一用户（`service install -user` 与 `--service-user` 取同一账号），否则续期后服务读不到新私钥，会一直使用旧证书直到过期。Windows 上 `issue-renew-cert.ps1` 同样会把这些目录的 ACL 重置为“当前用户、SYSTEM、Administrators”；以 LocalSystem 运行的 Windows 服务不受影响。

## 自动续期

先成功完成一次正式签发，再启用定时任务（尚无证书时 `schedule` 会给出警告）。续期不会强制重新签发未到期证书。lego v5 使用 `run` 统一处理签发与续期，并结合 ACME Renewal Information（ARI）和证书实际寿命决定续期时机。默认不固定为“90 天证书、30 天续期”；必要时可使用 `-RenewDays 30` / `--renew-days 30` 覆盖阈值。参见 [lego 命令参数](https://go-acme.github.io/lego/references/ref-flags/index.html)。

### Windows：`-Mode schedule`

在首次签发所用的同一 Windows 账号下执行（建议使用管理员 PowerShell，原因见下）：

```powershell
.\issue-renew-cert.ps1 -Mode schedule -LegoPath .\lego.exe
Start-ScheduledTask -TaskName tvb-transfer-renew
(Get-ScheduledTaskInfo -TaskName tvb-transfer-renew).LastTaskResult   # 应为 0
```

脚本注册（或覆盖更新）计划任务 `tvb-transfer-renew`：每天 03:17 和 15:17 触发，各带最多 30 分钟随机延迟；错过计划时间后尽快补跑；已有实例运行时不启动新实例；单次最长 2 小时。任务以当前用户、`S4U` 登录类型运行，即“无论用户是否登录都要运行”且**不保存密码**，不需要“使用最高权限运行”。重复执行是幂等的，修改参数后重新执行即可。

- 任务参数只包含脚本、lego、转发程序、配置文件等绝对路径和公开选项（`-DnsResolvers`、自定义目录、`-RenewDays`、`-Staging` 仅在显式指定时写入），不含 AccessKey 或播放密码；域名在每次运行时从 `config.json` 读取（显式 `-Domain` 时写入任务参数）。凭据仍由脚本从受保护的 `.secrets/` 读取。
- 非管理员账号注册 S4U 任务可能被拒绝，且运行 S4U 任务需要“作为批处理作业登录”权限（Windows Server 默认授予 Administrators）。遇到拒绝时可改用管理员 PowerShell；或加 `-TaskLogonType Interactive`（仅在该用户登录时运行），再在“任务计划程序”中把任务改为“无论用户是否登录都要运行”，只在 Windows 对话框中输入该用户的密码。
- 从压缩包解压的脚本若被执行策略拦截，先执行 `Unblock-File .\issue-renew-cert.ps1`。
- 删除任务：`.\issue-renew-cert.ps1 -Mode unschedule`。`-TaskName` 可指定其他任务名（注册和删除时使用相同名称）。

计算机关机、代理停止或网络不可用时不能续期；在“任务计划程序”的历史记录中检查结果。也可以完全手动创建任务：程序 `powershell.exe`，参数 `-NoProfile -NonInteractive -File "D:\tvb-transfer\issue-renew-cert.ps1" -Mode renew -LegoPath "D:\tvb-transfer\lego.exe"`，起始目录为安装目录，触发器同上。

### Linux：`--mode schedule`

使用 systemd 时以 root 执行，timer 以拥有 `.secrets/`、`.acme/` 的服务用户运行：

```bash
sudo bash ./issue-renew-cert.sh --mode schedule --lego /opt/tvb-transfer/lego --service-user tvb
sudo systemctl start tvb-transfer-renew.service
journalctl -u tvb-transfer-renew.service -n 50
systemctl list-timers tvb-transfer-renew.timer
```

脚本根据 `deploy/systemd/tvb-transfer-renew.service` 与 `.timer` 模板生成 `/etc/systemd/system/tvb-transfer-renew.{service,timer}`，执行 `daemon-reload` 并 `enable --now` timer：每天 03:17 和 15:17 触发，`RandomizedDelaySec=30min`，`Persistent=true`（关机错过的检查在开机后补跑）。重复执行会覆盖为最新参数。`--service-user` 省略时取 `.secrets/`（不存在时取安装目录）的属主，属主为 root 时拒绝，除非显式 `--service-user root`。`--print-only` 只打印将生成的 unit 和 crontab 行，不改动系统。删除：`sudo bash ./issue-renew-cert.sh --mode unschedule`。

**cron 备用方案**：不是 root 或没有 systemd 时，`--mode schedule` 不改动系统，只打印一行 crontab（分钟随机，每天 3 点和 15 点），例如：

```cron
42 3,15 * * * /usr/bin/bash /opt/tvb-transfer/issue-renew-cert.sh --mode renew --base-dir /opt/tvb-transfer --lego /opt/tvb-transfer/lego --relay /opt/tvb-transfer/tvb-transfer --config /opt/tvb-transfer/config.json
```

以服务用户执行 `crontab -e` 添加该行；先在同一用户终端手动运行命令部分，确认退出码为 0。cron 的 PATH 通常比交互终端精简，所以所有程序都使用绝对路径。路径中不能含空格或 `%` 等特殊字符，否则脚本会拒绝生成。两种方式下脚本都会加锁，避免同一 ACME 状态目录发生并发续期。

续期成功时，lego 默认生成包含中间证书的 `.acme/certificates/tvb.example.com.crt` 与对应 `.key`。脚本先写入临时文件，调用转发程序验证证书有效期、域名及私钥配对，再分别原子替换 `.certs/fullchain.pem`、`.certs/privkey.pem`。服务约每 5 秒重新检查证书；更新过程中继续使用先前有效的证书对，因此正常续期无需重启。两份文件不是一个文件系统事务：若部署期间断电/磁盘故障导致只替换一份，修复故障后重跑续期脚本即可从 `.acme/` 重新部署。

## 参数、测试与排查

### `Forbidden.RAM` / `alidns:DescribeDomains` / `ImplicitDeny`

这表示阿里云已识别调用身份，但没有匹配的允许策略，签发卡在查询域名列表。按日志中的 `AuthPrincipalDisplayName` 核对实际 RAM 用户 UID，并核对 `AuthPrincipalOwnerId` 是域名所属主账号。为这个用户授权，不能只给另一个用于登录控制台的用户授权。

`alidns:DescribeDomains` 必须单独使用 `Resource: "*"`，授权范围为账号级别；不能把它和增删记录一起限定为 `domain/example.com`。这是域名列表读取权限，记录增删仍按上面的域名 ARN 限制。确认策略已绑定给实际用户，且正确版本已设置为当前版本，然后重新执行原签发命令。参考 [DescribeDomains 授权信息](https://help.aliyun.com/zh/dns/api-alidns-2015-01-09-describedomains)、[DNS 资源组授权范围](https://help.aliyun.com/zh/dns/fine-grained-resource-control-using-resource-groups-3)。

脚本优先使用 `.secrets/` 中的本地凭据文件；文件存在时，仅修改 `ALICLOUD_ACCESS_KEY` / `ALICLOUD_SECRET_KEY` 环境变量不会切换身份。如果日志里的用户不是你准备授权的用户，在本机运行 `./issue-renew-cert.ps1 -Mode setup -ReplaceCredentials`（Linux：`bash ./issue-renew-cert.sh --mode setup --replace-credentials`）重新隐藏输入正确凭据。只补同一个用户的权限时，无需更换 AccessKey，也无需删除 `.acme/`。

### 其他参数与检查

- `-Domain` / `--domain`：默认读取配置文件中的 `tls.server_name`；缺失或仍为占位符 `tvb.example.com` 时报错。改域名时修改 `server_name` 与 DNS 即可，续期任务无需重建。
- `-ConfigPath` / `--config`：读取域名的配置文件，默认基础目录下的 `config.json`，相对路径按基础目录解析。若其中 `tls.cert_file` 与脚本的部署目标不一致（例如仍指向旧 `certs/`），脚本会给出警告。
- `-TaskName`、`-TaskLogonType`（Windows）及 `--service-user`、`--unit-name`、`--systemd-dir`、`--print-only`（Linux）：仅用于 `schedule` / `unschedule`，见上文。
- `-BaseDirectory` / `--base-dir`：默认脚本目录；`-CredentialDirectory`、`-StateDirectory`、`-CertificateDirectory`（Linux 同名连字符参数）可指定存放位置。相对路径按基础目录解析。把安装目录放在固定位置，不要在更新时删除 `.acme/`。
- `-RelayPath` / `--relay`：用于验证证书的转发程序；默认脚本目录中的 `tvb-transfer.exe` / `tvb-transfer`。
- `-DnsResolvers` / `--dns-resolvers`：递归 DNS 服务器，格式 `IP:端口`，多个用逗号分隔。优先使用该参数，其次使用 `LEGO_DNS_RESOLVERS` 环境变量，均未指定时默认 `223.5.5.5:53`。这个默认值同样适用于定时续期，无需设置当前终端环境变量。
- `-Staging` / `--staging`：使用测试 CA，状态强制保存在 `.acme-staging/`，证书强制写到 `.certs-staging/`；此模式不接受自定义状态/证书目录。测试证书不受播放器信任，不能作为正式播放证书；测试成功后去掉该参数重新正式签发。
- 脚本直接支持环境变量 `ALICLOUD_ACCESS_KEY`、`ALICLOUD_SECRET_KEY`，以及更适合计划任务的 `ALICLOUD_ACCESS_KEY_FILE`、`ALICLOUD_SECRET_KEY_FILE`。若默认 `.secrets/` 中存在凭据文件，则优先使用这些文件。STS 可额外设置 `ALICLOUD_SECURITY_TOKEN` 或 `ALICLOUD_SECURITY_TOKEN_FILE`，但定时任务需要保证临时令牌持续有效。参见 [lego AliDNS 配置](https://go-acme.github.io/lego/dns/alidns/)。
- DNS 传播检查的轮询窗口默认提高到 300 秒；单次 DNS 查询和后续 CA 验证可能使总时间更长。`waiting for record propagation` 表示仍在检查，失败时以末尾 `last error` 判断原因。若记录确实尚未传播，可调整 `ALICLOUD_PROPAGATION_TIMEOUT`；若是 DNS 查询超时，应修复查询链路。检查 `_acme-challenge.tvb.example.com` 的 TXT 是否能被公网权威 DNS 查询到，并避免其他 ACME 客户端同时操作这个验证名称。
- 脚本只读取 `config.json` 的 `tls.server_name` 与 `tls.cert_file`，不读取视频代理。若签发机器需要 HTTP 代理，可在相同任务环境设置 `HTTPS_PROXY=http://127.0.0.1:7897` 和 `HTTP_PROXY=http://127.0.0.1:7897`；DNS 查询仍需要正常出口。
- 访问报证书域名错误时，确认使用 `tvb.example.com` 而非 IP 或其他域名；没有证书或证书/私钥不匹配时，先运行 `tls-check`，再重新执行证书脚本。
- 这些脚本只接受 lego **v5**。已有 v4 状态目录不要直接混用；先备份并按 [官方迁移说明](https://go-acme.github.io/lego/migration/cli/index.html)迁移。新部署不需要执行迁移。

脚本只向终端输出进度，不创建日志文件；定时运行的输出分别见“任务计划程序”历史记录和 `journalctl -u tvb-transfer-renew.service`。DNS 凭据、ACME 账号文件和生产证书不会随发布包提供；必须在自己的服务器本地完成配置和首次签发。

### DNS 传播检查一直等待，末尾提示 `1.1.1.1:53: i/o timeout`

lego 5.5.2 在 Windows 上可能因无法读取 `/etc/resolv.conf` 而回退到 Cloudflare DNS，与 Windows DNS 服务使用的路径不同。此前出现过 TXT 已发布、但 lego 直连 `1.1.1.1:53` 超时的情况；用户普通 PowerShell 中查询 `223.5.5.5` 正常，因此脚本现默认使用这条已验证的路径。参考 [lego DNS 服务器选择实现](https://github.com/go-acme/lego/blob/v5.5.2/challenge/internal/client_nameservers.go)和 [官方参数](https://go-acme.github.io/lego/references/ref-flags/index.html)。

在自己的正常终端先检查：

```powershell
nslookup -timeout=2 -retry=1 -type=TXT _acme-challenge.tvb.example.com 223.5.5.5
```

等待原签发进程结束后，可显式指定 DNS 重试：

```powershell
.\issue-renew-cert.ps1 -Mode issue -LegoPath .\lego.exe -AcceptTOS -DnsResolvers '223.5.5.5:53'
```

自定义服务器时，续期任务也传同一个 `-DnsResolvers` 参数；Linux 使用 `--dns-resolvers`。递归 DNS 设置不会关闭权威 DNS 的传播检查，签发主机仍需能够查询权威 DNS。HTTP 代理只代理 HTTP/HTTPS 请求，不自动代理这类 UDP/TCP 53 查询。开发工具受限环境的查询超时也不等于正常用户终端超时，应在实际运行证书任务的终端验证。

