# Let's Encrypt 证书与自动续期

程序内置 [lego v5](https://go-acme.github.io/lego/)，用 **Let's Encrypt + 阿里云 DNS-01** 签发和续期证书。不需要下载 lego，也不需要脚本或计划任务；续期失败不影响播放，旧证书会用到过期为止。

下文以占位域名 `tvb.example.com`、公网端口 `8443` 为例，按实际部署替换。播放地址为 `https://tvb.example.com:8443/hls/live.m3u8`，公网 TCP `8443` 继续映射到本机 TCP `18080`。DNS-01 通过 `_acme-challenge.tvb.example.com` 的 TXT 记录验证域名，无需额外开放公网 80/443；`tvb` 原有的 CNAME 可以保留。签发服务器需要能向外访问 ACME/阿里云 HTTPS API，以及 DNS 服务器。参见 [Let's Encrypt 验证方式](https://letsencrypt.org/docs/challenge-types/)。

## 准备专用 RAM 凭据

1. 在阿里云为续期创建专用 RAM 用户及 AccessKey，只启用所需的 API 访问。不要使用主账号 AccessKey。
2. 创建下面的自定义权限策略，将 `YOUR_ALIBABA_CLOUD_ACCOUNT_ID` 替换为域名所属阿里云主账号 ID（不是 RAM 用户 UID）。
3. 在 RAM 控制台的“身份管理 → 用户”找到这组 AccessKey 所属用户，为其“新增授权”，选择上面的自定义策略，资源范围选择**账号级别**。仅创建策略不会自动授权；`DescribeDomains` 不支持资源组范围的授权，而记录操作仍由策略中的域名 ARN 限制。
4. 如果修改了已有策略，确认包含这些权限的版本已“设置为当前版本”。参考 [为 RAM 用户授权](https://help.aliyun.com/zh/ram/user-guide/grant-permissions-to-the-ram-user)、[管理策略版本](https://help.aliyun.com/zh/ram/manage-custom-policy-versions)。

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

## 首次签发

`tvb-transfer setup` 安装向导已经包含这一步。只处理证书时，按下面操作。

先在 `config.json` 中把 `tls.server_name` 改成自己的域名（仍为 `tvb.example.com` 时会拒绝运行），再在安装目录打开终端。Windows：

```powershell
.\tvb-transfer.exe cert setup
```

Linux 必须用运行服务的用户，否则服务读不到文件（用 root 运行会被拒绝）：

```bash
sudo -u tvb ./tvb-transfer cert setup
```

它会依次：

1. 提示输入 AccessKey ID 和 Secret。输入不显示，也不会进入命令历史。程序先创建并删除一条临时 TXT 记录来检查凭据，有效才保存到 `.secrets/`。
2. 显示 [Let's Encrypt 订户协议](https://letsencrypt.org/repository/)的地址，阅读并同意后输入 `yes`。
3. 签发证书并写到 `config.json` 指定的位置，默认是 `.certs/`。等待 DNS 生效可能需要几分钟。

已经完成的步骤会自动跳过，可以重复运行。`.secrets/` 中的凭据是明文，靠目录权限保护：Windows 只允许当前用户、SYSTEM 和管理员访问，Linux 为 `0700`/`0600`。不要把 `.secrets/`、`.acme/` 或私钥发到聊天或加入发布包。

更换 AccessKey：运行 `cert setup -replace-credentials`。新凭据通过检查才会替换旧的；完成后即可停用旧 AccessKey。

## 自动续期

服务启动几分钟后检查一次，之后约每 12 小时检查一次。剩余有效期不到三分之一（90 天的证书为 30 天），或 Let's Encrypt 要求提前更换时，就会续期。新证书先通过域名、有效期和私钥检查，才会替换旧证书；服务约 5 秒内自动加载，播放不中断。

续期失败时，日志会写明原因和当前证书的到期时间，下次检查时重试；剩余不到 3 天时改为每小时重试；已经没有有效证书时，前几次每 5 分钟重试。`/stats` 的 `certificate` 显示到期时间、最近一次检查和失败原因。也可以用命令查看：

```powershell
.\tvb-transfer.exe cert status
```

立即检查并在需要时续期（Linux 前面加 `sudo -u tvb`）；加 `-force` 会忽略到期时间重新签发，Let's Encrypt 对重复签发有次数限制，不要反复使用：

```powershell
.\tvb-transfer.exe cert renew
```

不希望程序续期时，在 `config.json` 的 `tls` 中写 `"auto_renew": false`。

## 从旧脚本切换

运行 `tvb-transfer setup` 可以一次完成下面的步骤，它会先询问再删除名为 `tvb-transfer-renew` 的旧任务。手动切换时：

以前用 `issue-renew-cert` 脚本和 lego 的部署，升级程序后：

1. 确认 `config.json` 中没有 `"auto_renew": false`，再运行一次 `cert setup`。它沿用已有的凭据、Let's Encrypt 账号和证书，未到期时不会重新签发。
2. 重启服务，十分钟后确认 `/stats` 的 `certificate` 中 `auto_renew` 为 `true` 且没有 `last_error`。
3. 删除旧的续期任务。Windows：

   ```powershell
   .\issue-renew-cert.ps1 -Mode unschedule
   ```

   Linux：

   ```bash
   sudo bash ./issue-renew-cert.sh --mode unschedule
   ```

4. 之后可以删除 `lego.exe`（Linux：`lego`）。**保留 `.secrets/`、`.acme/` 和 `.certs/`。**

两种方式使用相同的目录和锁文件，切换期间同时存在也不会冲突。脚本仍随发布包提供，用于删除旧任务和作为备用，参数见 `.\issue-renew-cert.ps1` 开头的说明和 `bash ./issue-renew-cert.sh --help`；不再增加新功能。

## 测试与排查

### `Forbidden.RAM` / `alidns:DescribeDomains` / `ImplicitDeny`

这表示阿里云已识别调用身份，但没有匹配的允许策略，签发卡在查询域名列表。按日志中的 `AuthPrincipalDisplayName` 核对实际 RAM 用户 UID，并核对 `AuthPrincipalOwnerId` 是域名所属主账号。为这个用户授权，不能只给另一个用于登录控制台的用户授权。

`alidns:DescribeDomains` 必须单独使用 `Resource: "*"`，授权范围为账号级别；不能把它和增删记录一起限定为 `domain/example.com`。这是域名列表读取权限，记录增删仍按上面的域名 ARN 限制。确认策略已绑定给实际用户，且正确版本已设置为当前版本，然后重新执行原签发命令。参考 [DescribeDomains 授权信息](https://help.aliyun.com/zh/dns/api-alidns-2015-01-09-describedomains)、[DNS 资源组授权范围](https://help.aliyun.com/zh/dns/fine-grained-resource-control-using-resource-groups-3)。

如果日志里的用户不是你准备授权的用户，运行 `cert setup -replace-credentials` 重新输入正确的凭据。只补同一个用户的权限时，无需更换 AccessKey，也无需删除 `.acme/`。

### 先用测试证书验证

不确定权限或网络是否正确时，可以先向 Let's Encrypt 的测试环境申请。它没有严格的次数限制，文件写到 `.acme-staging/` 和 `.certs-staging/`，不影响正式证书；测试证书不受播放器信任：

```powershell
.\tvb-transfer.exe cert setup -staging
```

### DNS 检查一直等待或超时

程序会等 `_acme-challenge` 记录生效，最多约 5 分钟。默认使用 `223.5.5.5:53` 查询，也需要能直接访问域名的权威 DNS 服务器。HTTP 代理不会代理 DNS 查询。先在同一台机器上检查：

```powershell
nslookup -timeout=2 -retry=1 -type=TXT _acme-challenge.tvb.example.com 223.5.5.5
```

需要换用其他 DNS 服务器时，在 `config.json` 的 `tls` 中写 `"dns_resolvers": "119.29.29.29:53"`，多个用逗号分隔。避免其他 ACME 客户端（例如 Caddy）同时为这个域名申请证书。

### 无法连接 Let's Encrypt 或阿里云

签发直接连接这两个服务，不使用 `config.json` 中的 `proxy`。确实需要代理时，在 Windows 当前终端中这样签发：

```powershell
$env:HTTPS_PROXY = 'http://127.0.0.1:7897'
.\tvb-transfer.exe cert setup
```

Linux：

```bash
sudo -u tvb env HTTPS_PROXY=http://127.0.0.1:7897 ./tvb-transfer cert setup
```

服务自动续期时也要设置。Windows 添加系统环境变量 `HTTPS_PROXY`，再重启电脑（只重启服务可能读不到新变量）。Linux 运行 `sudo systemctl edit tvb-transfer`，写入以下内容，再运行 `sudo systemctl restart tvb-transfer`：

```ini
[Service]
Environment=HTTPS_PROXY=http://127.0.0.1:7897
```

### 其他

- 修改域名：改 `tls.server_name` 和 DNS，运行 `cert setup`，再重启服务。
- 证书已过期（例如电脑长期关机）：设置过自动续期的服务仍会启动，并立即申请新证书，成功前拒绝所有连接。没有设置过时服务不能启动，运行 `cert setup` 后再启动。
- 检查证书与私钥是否匹配：`tls-check -cert .certs/fullchain.pem -key .certs/privkey.pem -server-name tvb.example.com`。检查全部配置：`check`。
- 播放器报域名错误时，确认使用证书对应的域名，而不是 IP 或其他域名。
- 更换安装目录时，一并移动 `.secrets/`、`.acme/` 和 `.certs/`。
