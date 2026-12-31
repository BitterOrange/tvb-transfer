# 直播桌面 Live Launcher

给 Google TV Streamer 用的桌面（launcher）客户端：开机、唤醒或按 Home 键都直接播放本仓库服务端转发的直播。需求与验收标准见 [AGENTS.md 第 6 节](../AGENTS.md)，设备部署步骤见 [README 的"Google TV 桌面客户端"一节](../README.md#google-tv-桌面客户端直播桌面)。

包名 `io.github.bitterorange.livelauncher`。安装到设备后不要再改：对系统来说改名等于换了一个 app。

## 构建

需要 JDK 17 或更新版本，以及 Android SDK 的 `platform-tools`、`platforms;android-37.0`、`build-tools;36.0.0`。SDK 位置写在 `android/local.properties`（`sdk.dir=...`，不入库）或环境变量 `ANDROID_HOME`。Gradle 由仓库内的 wrapper 下载并校验。

```bash
cd android
./gradlew :app:testDebugUnitTest :app:testReleaseUnitTest :app:lintDebug :app:assembleDebug
```

Windows 用 `.\gradlew.bat`，参数相同。单元测试不需要签名密钥、设备或外网服务。

debug 版包名带 `.debug` 后缀，并且**不声明 HOME**，可与正式版并存，但不能用来测试桌面行为。

### 正式签名

keystore 只放在仓库之外：

```bash
keytool -genkeypair -v -keystore ~/keys/live-launcher.jks -alias live-launcher -keyalg RSA -keysize 4096 -validity 10000
```

构建时通过环境变量提供，或在 `~/.gradle/gradle.properties` 中写对应属性：

| 环境变量 | Gradle 属性 |
| --- | --- |
| `LIVE_LAUNCHER_KEYSTORE`（绝对路径） | `liveLauncher.keystore` |
| `LIVE_LAUNCHER_KEYSTORE_PASSWORD` | `liveLauncher.keystorePassword` |
| `LIVE_LAUNCHER_KEY_ALIAS` | `liveLauncher.keyAlias` |
| `LIVE_LAUNCHER_KEY_PASSWORD`（可省略，默认同上面的密码） | `liveLauncher.keyPassword` |

```bash
./gradlew :app:assembleRelease "-PliveLauncher.version=1.2.3"
```

输出为 `app/build/outputs/apk/release/app-release.apk`。未配置签名时构建会失败，不会退回 debug 签名。**keystore 和密码至少备份两处**：丢失后无法升级，只能先恢复原生桌面再卸载重装。服务端的 `tvb-transfer update` 也只信任这把密钥签名的版本，更换密钥需同时更新仓库中的 `release-key.pub`，已安装的服务端则要手动升级一次。

版本号由 `-PliveLauncher.version` 指定（省略时为 `1.0.0`），`versionCode` 自动换算为"主 × 1000000 + 次 × 1000 + 修订"。新版本必须大于电视上已装的版本，否则无法覆盖安装。

### 由 GitHub 自动签名发布

在 `main` 上[手动运行发版流程](../README.md#持续集成与发版)后，GitHub 会构建、签名并发布 `live-launcher.apk`。先在仓库的 **Settings → Environments** 新建名为 `release` 的环境，在 **Deployment branches and tags** 中只允许分支 `main`，勾选 **Required reviewers** 并添加自己（不要勾选 Prevent self-review）。限制为 `main` 后，其他分支上改过的流程读不到密钥；审批则确保每次签名都经过你本人。

然后添加以下 Environment secrets：

| Secret | 内容 |
| --- | --- |
| `LIVE_LAUNCHER_KEYSTORE_BASE64` | keystore 文件的 Base64 |
| `LIVE_LAUNCHER_KEYSTORE_PASSWORD` | keystore 密码 |
| `LIVE_LAUNCHER_KEY_ALIAS` | 密钥别名，例如 `live-launcher` |
| `LIVE_LAUNCHER_KEY_PASSWORD` | 可省略，默认同 keystore 密码 |

生成 Base64 文件，把内容粘贴到 Secret 后立即删除该文件：

```bash
base64 < ~/keys/live-launcher.jks | tr -d '\n' > ~/keys/live-launcher.b64
```

Windows PowerShell：

```powershell
[Convert]::ToBase64String([IO.File]::ReadAllBytes("$HOME\keys\live-launcher.jks")) | Set-Clipboard
```

本地构建和自动发布必须使用同一个 keystore。流程摘要会显示签名证书的 SHA-256，每次发布应当相同。

## 代码结构

| 位置（`app/src/main/java/.../livelauncher/`） | 职责 |
| --- | --- |
| `MainActivity.kt` | 桌面界面：视频、大字提示、按键策略、返回键、Home、安全模式 |
| `App.kt` | 进程级对象，按需创建，安全模式下不碰 Keystore、网络和播放器 |
| `config/` | 配置解析与校验、Keystore 加密存储、adb 配置入口 `ProvisionProvider` |
| `network/` | 只向配置的服务器附加 Basic 认证；`AuthGate` 是 401/429 的统一等待闸门 |
| `player/` | 唯一的播放器与恢复控制器、错误分类、重试间隔、音轨选择、每种分辨率使用新解码器的 `VideoRenderers` |
| `adb/` | 与本机无线调试配对和通信的最小实现（SPAKE2、TLS、adb 协议、端口发现），只连接 `127.0.0.1` |
| `home/` | "设为默认桌面"：临时手机页面 `PhonePage`、流程 `HomeSetup`、固定命令与失败恢复 `HomeSwitch`、保持页面可用的前台服务 |
| `recovery/` | 崩溃记录、崩溃循环检测（安全模式）、小型状态存储 |
| `ui/` | 隐藏按键序列、维护页、切换清晰度时的淡入过渡 `QualityFade` |

修改时注意：

- 所有重试触发（Home、唤醒、网络恢复、看门狗）都必须经过 `PlaybackController`。服务端每个 IP 每分钟只允许 5 次登录失败，绕过闸门会把自己锁在外面。
- 日志、诊断页和崩溃记录只写类名与错误码；异常消息和 URL 可能带签名地址。release 版关闭 Media3 自身的日志，debug 版保留，其中会出现服务器地址。
- 主 Activity 必须导出，因此忽略所有 Intent extras；配置只能从 `ProvisionProvider`（要求 `android.permission.DUMP`）或维护页进入。
- 只有在有人配对并在手机页面上确认后，才能停用原生桌面，绝不自动执行。发给 adb 的命令全部固定写在 `HomeSwitch.kt`，不接受外部输入。
- 依赖版本整组固定在 `gradle/libs.versions.toml`；Media3 的多数接口标为 `@UnstableApi`，升级后要重跑全部测试并复查 `player/`。
