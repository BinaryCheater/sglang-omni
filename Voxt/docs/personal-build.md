# 自用版 Voxt：编译、切换、换回

本页只适用于这个 fork。命令都在 `Voxt/` 目录下运行。

## 1. 编译

```sh
scripts/personal-build.sh
```

成品是 `build/darwin-arm64/Voxt.app`。脚本不会安装或打开它，也不碰正在用的 Voxt。它调用 [release.sh](../scripts/release.sh) 编译 app 和三个 Swift 进程（`voxtnew-helper`、`voxtnew-ane`、`voxtnew-speaker`），再运行 `release-verify.sh` 检查，另外只做三件事：

- **版本号**写成 `2.2.0-personal.日期.g提交号`，在 设置 → 关于 能看到。自用版没有更新源，不会被正式版覆盖。没有更新源的版本如果版本号像正式版，仍会每天查 GitHub 并提示下载（`checksReleases`，`app/updates_github.go`）；这个版本号让它也不查。要升级就重新编译。
- **Omni 运行时**（语音识别）：自己编译要装 Metal 工具链。脚本改为找一个运行时源码和当前分支完全相同的官方版本（含测试版），下载它，检查官方签名后取出运行时，存在 `build/personal/`，下次直接用。2.2.0 里的运行时不能用：源码已经变了，还缺 `meeting_voice_encoder`。如果改过 `sglang_omni_mlx/native`，就没有相同的官方版本，需要先运行 `xcodebuild -downloadComponent MetalToolchain`，脚本会提示。
- **提示音**从已安装的 Voxt 复制，编译结束后删掉，不进仓库。

第一次编译会下载约 70 MB 的官方包，SwiftPM 还会完整克隆约 300 MB 的 FluidAudio，网络慢时可能很久；之后有缓存。

## 2. 签名和权限

macOS 按“bundle ID + 签名要求”记住麦克风、辅助功能、输入监听、系统录音、屏幕录制这些权限：

| 签名 | macOS 认的是 | 重新编译后 |
|---|---|---|
| 没有证书（ad hoc） | 这一次编译的哈希 | 每次都要重新授权 |
| Apple Development 证书 | bundle ID + 你的证书名 | 权限保留 |
| 官方版 | bundle ID + 官方 Team ID | 官方更新之间保留 |

所以官方版和自用版之间每换一次，都要重新授权一次；长期使用建议做一张免费证书。API key 不受影响：它们由 `/usr/bin/security` 存取，不看 Voxt 的签名。

### 免费证书（只做一次）

菜单名以你装的 Xcode 为准。

1. 打开 Xcode → Settings… → Accounts，点 **+**，选 Apple Account，登录自己的 Apple 账户。不用加入付费开发者计划。
2. 选中这个账户和名为 “(Personal Team)” 的团队，点 **Manage Certificates…**。
3. 点左下角 **+** → **Apple Development**，出现一行新证书后点 Done。
4. 在“终端”运行 `security find-identity -v -p codesigning`，应看到一行 `"Apple Development: …"`，最后是 `1 valid identities found`。
5. 重新运行 `scripts/personal-build.sh`，它会自动使用这张证书。系统询问 codesign 能否使用钥匙串里的密钥时，输入 Mac 登录密码并点“始终允许”。

有多张这种证书时，脚本会停下，要求用 `VOXTNEW_SIGN_IDENTITY` 指定一张的 SHA-1。`VOXTNEW_SIGN_IDENTITY=-` 强制不用证书。签名时要联网取 Apple 的时间戳。证书到期后按同样步骤再做一张；证书名如果变了，要再授权一次。

不要把用证书签名的 app 或 dmg 发给别人：签名里有证书名，也就是你的账户信息。

## 3. 换成自用版

1. 没有会议或转录在进行时，从菜单栏图标退出 Voxt。
2. 运行：
   ```sh
   scripts/personal-switch.sh install
   ```
   它把当时的 app 和数据（`~/Library/Application Support/VoxtNew`）放进 `~/Voxt Backups/日期-时间…/`，再装上自用版，最后打印换回的命令。Voxt 还在运行时它会拒绝，什么都不改；中途失败会恢复原样。它从不删除旧 app 或数据。
3. 清掉旧授权，再打开 Voxt，按提示重新授权：
   ```sh
   tccutil reset All dev.hehehai.voxtnew
   open /Applications/Voxt.app
   ```
   如果 系统设置 → 隐私与安全性 里的开关开着却不起作用，用 − 删掉 Voxt 再重新添加。

以后更新自用版也是第 1、2 步；用同一张证书时不用做第 3 步。

如果提示 `Operation not permitted`，在 系统设置 → 隐私与安全性 → App 管理 里允许运行命令的程序（例如“终端”），再运行一次。

备份放在同一个磁盘上，是 APFS 克隆，开始几乎不占空间，但不能防磁盘损坏。确认不需要以后，可以自己在 Finder 里删除旧备份。模型在 `~/Library/Application Support/SGLang Omni/models`，两个版本共用，不在备份里。

## 4. 换回官方版

先退出 Voxt，再运行安装时打印的命令：

```sh
scripts/personal-switch.sh restore "$HOME/Voxt Backups/日期-时间…"          # 换回 app，保留现在的数据
scripts/personal-switch.sh restore "$HOME/Voxt Backups/日期-时间…" --data   # app 和数据都回到备份那一刻
```

平时用第一条，自用期间的历史和会议都还在。第二条只在数据出问题时用；换下来的数据也会存进新的备份文件夹。然后同样做一次上面的第 3 步。

## 5. 数据能不能被 2.2.0 读取

可以。对比的是 `voxt-v2.2.0` 和 `1c88dc3d9`：

- **数据库**：两边都是第 13 版（`internal/store/sqlitestore/migrations/` 没有变化），打开时不会迁移。新版会议写入的仍是原有的表和列。
- **设置**：两边的 `settings.Version` 都是 8。自用版多了五项：`appearance.font`，以及会议的 `liveSpeakers`、`powerSaving`、`powerSavingModel`、`powerSavingLiveOnly`（`internal/settings/settings.go`、`meeting.go`）。2.2.0 读取时忽略它们；但只要在 2.2.0 里保存过任何设置，它们就会丢失（`Store.Update` 写回整份设置，`internal/settings/service.go`），再换到自用版时要重新打开。其他设置、历史和会议不受影响。

**以后合并新功能时再查一次**：

```sh
git diff --stat voxt-v2.2.0 HEAD -- internal/store/sqlitestore/migrations
```

如果有输出，说明数据库升级了，2.2.0 会拒绝打开它（`Open`，`internal/store/sqlitestore/sqlitestore.go`：“newer than this app's”）。那时换回 2.2.0 必须加 `--data`，换到自用版之后的新记录只留在备份里。
