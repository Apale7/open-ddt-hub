# Open DDT Hub 架构设计说明

本文档说明 Open DDT Hub 的核心运行架构、原生宿主机制、多账号隔离模型及被动协议感知方案。

---

## 1. 总体分层架构

```text
+-------------------------------------------------------------------+
|  Main Shell (OpenDDTHub.exe)                                      |
|  Win32 主窗体 (Per-Monitor DPI v2) + 嵌入式 WebView2 Vue 3 工作台    |
|  - 分组账号管理 (DPAPI 加密 store.json)                            |
|  - 本地 HTTP/SSE 控制面 (127.0.0.1)                                |
|  - WebView2 隔离登录页 (7road / QQGame / 4399)                     |
|  - 屏幕参考线透明浮层 (GDI+/LayeredWindow) & 独立力度表浮窗           |
+-----------------------------+-------------------------------------+
                              | stdin (LaunchPayload)
                              | 256B 无锁 SHM + stdout JSON 事件流
                              v
+-------------------------------------------------------------------+
|  Isolated Worker (--worker, per logged-in account, Win32 JobObj)  |
|  - 独立 WinINet Cookie 环境 + 独立 WASAPI 音频会话                   |
|  - 本地被动桥接 ClassicBridge (127.0.0.1 HTTP + TCP + 843 Policy)   |
|  - RoomTracker 只读解帧器 (频道 / 房号 / 副本战斗 / 回合倒计时)       |
|  - Flash 19 ActiveX 宿主 (LoadLibraryW + DllGetClassObject)        |
|    * 严格 5:3 StageReferance ScaleGuard 自愈                       |
|    * GDI32 IAT Hook: 宋体 -> DDT Hub UI 灰度抗锯齿          |
|    * timeGetTime / QPC IAT Hook: 毫秒级平滑时间轴变速               |
|    * RectVisible / IsWindowVisible / EcoQoS: 三层后台防降频同步     |
+-------------------------------------------------------------------+
```

---

## 2. 免注册表 Flash 19 原生宿主与 `DirectNative` 渲染

### 2.1 零注册表 ActiveX 加载与系统级运行时自适应（`internal/runtime` + `internal/flashhost`）
- **本地与系统级双轨探测**：`internal/runtime` 会按「本地导入目录 `runtime\flash\*.ocx` → 64 位 Windows COM 注册表 `CLSID\{D27CDB6E-AE6D-11cf-96B8-444553540000}\InprocServer32` → `%SystemRoot%\System32\Macromed\Flash\*.ocx`」自动发现可用控件，经纯 Go PE64（`AMD64` + 导出 `DllGetClassObject`）校验过滤掉 32 位与 PPAPI/NPAPI 插件，并支持在设置页随时下拉切换且持久化至 `Preferences.FlashOCXPath`。
- **隔离加载**：工作进程仍通过 `LoadLibraryW` 直接加载选定的 OCX 路径并调用 `DllGetClassObject` 获取 `IClassFactory` 创建 `IShockwaveFlash` COM 实例，仅对该模块自身 PE64 导入表执行进程内 IAT Hook，不改动系统全局注册表环境。

### 2.2 严格 `5:3` 等比缩放与两段式 `ScaleGuard` 自愈
- 经典服 `Loading.swf` 加载初期会强制将舞台设为 `stage.scaleMode = "noScale"` 且 `stage.align = "TL"`；若此时宿主窗口尺寸并非 `1000×600`，游戏内部的 `StageReferance.stageWidth / stageHeight` 会永久锁死在错误宽高，造成居中弹窗（如系统提示框）明显向右下角偏移。
- **两段式自愈机制**：`ScaleGuard` 检测到客户端进入 `NoScale` 时，短暂将 ActiveX `SetObjectRects` 归位至 `1000×600` 保持约 2 帧使游戏 `Event.RESIZE` 完成初始化，随后切换 `ScaleMode = "ShowAll"` 并铺满主壳右区严格内接的 `5:3` 游戏视口，兼顾无黑边、锐利矢量渲染与 `0.0px` 鼠标点击映射精度。

### 2.3 Mac 风格字体抗锯齿与时间轴变速
- **GDI32 IAT 字体映射（`font_hook_windows.go`）**：经典服默认以 `PROOF_QUALITY` 请求 GBK `宋体`/`新宋体` 1 位点阵字体。通过仅对 `Flash64_19_0_0_162.ocx` 自身 PE64 导入表中的 `CreateFontIndirectA/W` 执行进程内 IAT Hook，将其重映射为 `DDT Hub UI` + `ANTIALIASED_QUALITY` + `OUT_TT_ONLY_PRECIS`。常规与粗体从内置字体包释放到数据目录，使用进程私有加载，无需联网或安装系统字体。可在设置中开关（重启对应账号进程恢复 100% 原生宋体输出）。
- **时间轴变速（`speed_hook_windows.go`）**：拦截 `Flash64_19_0_0_162.ocx` 导入的 `timeGetTime`、`QueryPerformanceCounter` 与 `GetTickCount`，以连续时间累积器（Cumulative Time Accumulator）维持单调不回退的虚拟时钟（`0.01× ~ 256×`），避免切倍速瞬间动画闪跳或断流。

### 2.4 三层后台防降频与智能同步（`bg_sync_windows.go` & `internal/worker/bg_policy.go`）
- Adobe Flash 19 在窗口隐藏时通过 `IsWindowVisible`、`IsIconic` 与 GDI `RectVisible` 识别不可见状态并主动降频至约 `3.3fps`，导致切后台挂机或副本过图卡死。
- Open DDT Hub 在 `Flash64_19_0_0_162.ocx` 导入表上按需启用可见性响应，结合 `SetProcessInformation(ProcessPowerThrottling)` 关闭 Windows EcoQoS 节流，支持三种后台模式：
  - 关闭（`off`）时，允许后台自然降频。默认开启的“加速时同步房间和战斗”仅在手动加速时临时应用智能同步规则，可单独关闭。
  - 智能同步（`smart`）依据 `RoomTracker` 感知房间和战斗状态。离开房间后保留短暂宽限，再允许自然降频。
  - 始终同步（`always`）让后台账号持续按指定倍率推进。
- 手动加速时优先保障动画和时钟的推进，前台绘制目标上限约为 60 次/秒。标准档仅在手动加速时临时启用计时和调度保障。恢复原速或减速后释放，后台画面保活继续使用独立的绘制策略。

---

## 3. 多渠道 WebView2 登录与无缝接管

- 通过 `internal/protocol/channels.go` 与 `internal/shell/channel_browser_windows.go` 统一抽象 **第七大道经典服**、**QQ 游戏大厅** 与 **4399 怀旧版** 渠道配置。
- 每个账号使用独立的 `UserDataFolder`，保障 Cookie、扫码态与会话互相隔离；用户完成官方登录页面（支持安全预填账号密码或扫码/短信登录）并选区进入游戏页后，外壳自动提取 `Loading.swf` 与 `FlashVars` 参数并移交给隔离的原生 Flash 工作子进程启动。

---

## 4. 本地被动协议透明桥接与回合提醒

- `internal/protocol/bridge.go` 在工作进程本地启动 `127.0.0.1` 透明 HTTP 与 TCP 转发器（含本地 `843` / 内联 `<policy-file-request/>` 策略响应）：仅在发往 Flash 的 `config.xml` 与 `ServerList.ashx` 响应中将通讯指向本地回环端口，不安装系统驱动，不修改任何 SWF，不向服务端注入额外数据包。
- `internal/protocol/stream_codec.go` 通过比对经典服服务端下行首包已知 20 字节包头结构纯数学还原出 8 字节滚动会话密钥（并校验 `(0x77 + sum(plain[6:])) & 0x7F7F`），无需内存读取即可连续解码双向明文业务帧。
- `internal/protocol/room_tracker.go`、`internal/protocol/labyrinth_tracker.go` 与 `internal/protocol/mail_tracker.go` 基于解帧结果被动维护房间/副本/回合状态、60 层勇士秘境进度与邮箱纯计数摘要，供内置界面与可选的本地只读插件 API（[docs/plugin-api-v1.md](plugin-api-v1.md)）复用。
- 本地插件只读 API（`internal/shell/plugin_api_windows.go`）默认关闭，仅在用户主动开启后监听本机 `127.0.0.1` 独立端口并写入 `<dataDir>/plugin_api.json`，使用与工作台和 Worker 完全隔离的只读 Bearer 令牌，严格通过显式白名单输出公开 JSON 契约。

---

## 5. 多账号进程隔离与存储安全

- **主从通信**：主壳不直接读取或解析子进程私有内存；`stdin` 一次性传递 `LaunchPayload`（避免出现在任务管理器命令行参数中），游戏期间仅通过 `stdout` JSON Lines 上报状态及 256 字节无锁共享内存 (`shm_windows.go`) 实时调节视口坐标、焦点与快捷键。
- **窗口焦点保护与僵尸防护**：每个子进程加入同一个 Windows Job Object（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`），主壳意外崩溃或强杀时操作系统自动清理全部后台 Flash 进程。
- **凭证安全**：`internal/account/dpapi_windows.go` 调用 Windows CryptProtectData/CryptUnprotectData 对保存的密码密文进行本机用户态绑定加密；日志收集与问题排查诊断面板会对所有 URL 参数及 Cookie 凭据执行正则脱敏。

---

## 6. 工作台模式、逻辑分组与独立窗口

- **持久化工作台模式**：Windows 下在「设置 → 界面与模块 → 工作台模式」可持久化切换「列表 · 单窗口」与「网格 · 独立窗口」，切换与弹出/收回均复用既有 Worker 与游戏连接。主舞台停靠账号（`dockedSessionID`）与当前操作焦点（`activeSessionID`）分离，声音跟随、快捷键与直播采集按实际焦点或锁定目标工作。
- **逻辑分组与运行归属**：`internal/account/teams.go` 持久化跨区服、跨渠道、可复用成员的逻辑分组与窗口布局；`internal/shell/runtime_teams_windows.go` 在内存中维护每个在线会话至多一个运行归属，全组登录和组内批量登录可无感接管其他分组的本地在线成员。
- **独立窗口与任务栏代理**：`internal/shell/detached*_windows.go` 提供 24 DIP 自绘标题栏、底部原生紧凑力度表与辅助线适配；`internal/shell/window_actions_windows.go` 实现平铺、四角交叠排列及跨显示器/多 DPI 布局保存与恢复；`internal/shell/taskbar*_windows.go` 通过每窗口 AppUserModelID 与 `ITaskbarList3` 提供按运行分组聚合的彩色编号手柄图标、整组前置/最小化与 Windows 原生缩略图预览。
