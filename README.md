# Open DDT Hub

面向 **《弹弹堂经典服（怀旧版）》** 的轻量级开源多开桌面工作台，基于 **纯 Go（`CGO_ENABLED=0`）+ 原生 Win32 COM 免注册 Flash 19 ActiveX 宿主 + WebView2（Vue 3）** 构建。

> **合规与二进制声明**：本仓库及自动发布的 Release 仅包含开源代码与主程序外壳，**不内置也不在线分发任何 Adobe Flash 二进制文件**。使用前需自行准备经校验的 64 位 `Flash64_19_0_0_162.ocx`（详见下方 [运行前提与 OCX 导入](#运行前提与-ocx-导入)）。

---

## 核心特性

### 1. 纯 Go 免注册 Flash 19 原生宿主
- 通过 `LoadLibraryW` + `DllGetClassObject` 免安装、免写系统注册表直接加载本地 64 位 `Flash64_19_0_0_162.ocx`。
- 使用 `WMode="Direct"` 原生窗口直出画面，无额外离屏抓帧延迟，兼容 Windows 10 / 11 高 DPI 显示环境。
- **严格 `5:3` 等比缩放与 `ScaleGuard` 自愈**：内置标准（`1000×600`）、中（`1250×750`）、大（`1500×900`）及最大化居中 4 档窗口尺寸与 `Per-Monitor DPI v2` 自动换算，修复进入经典服后 `StageReferance` 缓存错位导致的弹窗偏移或黑边问题。

### 2. 三层防降频后台同步 & Mac 风格字体增强
- **后台帧率防降频（`off` / `smart` / `always`）**：通过进程内 IAT 拦截搭配 Win32 EcoQoS 与精确定时器调度，支持「完全省电 / 智能副本战斗同步 / 始终同步 25fps」，切到后台多开窗口无需抢焦点即可持续加载与同步房间战斗画面。
- **高清字体抗锯齿增强**：可选将经典服默认 1 位点阵「宋体 / 新宋体」在进程内实时映射为 `Microsoft YaHei UI` 灰度矢量抗锯齿，解决人物名、聊天框与道具描述锯齿发虚问题；如需兼容传统图色脚本，也可在设置中一键切换回原生宋体输出。

### 3. 多账号进程级隔离与 DPAPI 安全存储
- **独立子进程隔离**：每个已登录账号在独立的无黑框工作子进程中运行，绑定 Windows Job Object 防止父进程异常退出残留僵尸进程。
- **零命令行敏感信息泄露**：登录与启动上下文通过匿名 `stdin` 管道单次投递；主壳与子进程通过 256B 无锁共享内存控制块切换焦点，实测 `<1ms` 秒切。
- **独立音频控制与跟随**：基于 WASAPI `ISimpleAudioVolume` 实现单个账号独立静音、全局一键静音以及「声音跟随当前焦点账号」。
- **本机加密存储**：账号密码经 Windows DPAPI 加密后写入本地 `store.json`；同时支持**标准模式**（`%AppData%\ddt-hub`）与**便携模式**（同级创建 `ddthub-data/` 目录或 `.portable` 文件）。

### 4. 多渠道 WebView2 桌面登录与辅助工具集
- **多渠道适配**：支持 **第七大道经典服**、**QQ 游戏大厅**、**4399 怀旧版**，按账号隔离 WebView2 `UserDataFolder` 会话 Cookie，支持官网密码安全预填、扫码及短信登录，完成进服解析后自动接管至原生 Flash 容器。
- **时间轴变速**：基于 Flash 进程内 `timeGetTime` / `QueryPerformanceCounter` IAT Hook 实现 `0.01x` ~ `256.0x` 平滑调速，支持「全局 / 仅当前账号」、自定义快捷键与预设档位。
- **被动协议流式感知（零驱动 / 零改包 / 零内存读写）**：通过本地 `127.0.0.1` HTTP + TCP 透明桥接与 `RoomTracker` 状态机，实时识别所在频道、副本房间状态与战斗「轮到出手」倒计时提醒，配合音频提示快速切号。
- **屏幕测量参考线与力度表**：内置透明置顶间距标尺、高度等分参考线，以及支持侧栏停靠或置顶独立浮窗的常用高抛/半抛/65度/30度力度查询表。

---

## 运行前提与 OCX 导入

1. **操作系统**：Windows 10 / Windows 11（64 位 `amd64`）。
2. **WebView2 Runtime**：Windows 11 默认自带；如 Windows 10 精简版缺失，请安装 Microsoft Edge WebView2 常青版运行时。
3. **本地 64 位 Flash ActiveX（必须自备）**：
   - 文件名：`Flash64_19_0_0_162.ocx`
   - 预期 SHA-256 校验值：
     ```text
     fe228f6e53ea364a3a225104c4ff8831b23370f1b95cdb9e4023d87ae2d64aab
     ```
   - 准备方式：启动程序后进入「设置 → 存储与运维」，点击 **浏览选择并导入 OCX...** 或手动输入路径导入（程序会自动校验文件签名/哈希并复制到运行时目录）。也可手动将文件放置于：
     - 标准模式：`%AppData%\ddt-hub\runtime\flash\Flash64_19_0_0_162.ocx`
     - 便携模式：与 `OpenDDTHub.exe` 同级的 `ddthub-data\runtime\flash\Flash64_19_0_0_162.ocx`

---

## 快速开始

### 方式一：下载 GitHub Release

1. 前往 [Releases](../../releases) 下载最新的 `OpenDDTHub-v*-windows-amd64.zip`。
2. 解压到任意英文或中文目录，双击运行 `OpenDDTHub.exe`。
3. 首次使用在设置界面导入自备的 `Flash64_19_0_0_162.ocx`，添加分组与账号即可通过官方登录页进入游戏。

> **提示**：如需开启便携模式（所有账号、WebView2 缓存与运行时集中放在当前目录，方便 U 盘或迁移），请在 `OpenDDTHub.exe` 同级目录新建空文件 `.portable` 或空文件夹 `ddthub-data`。

### 方式二：从源码本地构建

前置依赖：
- Go `1.25+`（纯 Go 构建，无需安装 GCC / CGO）
- Node.js `22+` 与 `pnpm 10+`

```powershell
# 1. 构建内嵌 Vue 3 前端工作台（产物将嵌入 internal/web 资源）
pnpm --dir web install --frozen-lockfile
pnpm --dir web build

# 2. 运行全部单元测试（Windows 下包含完整宿主、协议与窗口集成测试）
go test ./...

# 3. 生成内嵌应用图标与 PE 版本资源 (.syso)
go run ./cmd/genwinres

# 4. 纯 Go 编译单文件无黑框可执行程序
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags "-H=windowsgui -s -w" -o OpenDDTHub.exe ./cmd/ddthub
```

---

## 目录结构

```text
open-ddt-hub/
├── .github/workflows/
│   └── release.yml         # 推送自动测试、编译、打包并生成中文更新日志
├── assets/                 # 应用图标资源 (.ico / .png)
├── cmd/
│   ├── ddthub/             # 主程序统一入口（主壳 GUI / --worker 隔离子进程）
│   └── genwinres/          # 应用图标与版本 PE 资源 (.syso) 生成工具
├── docs/
│   └── architecture.md     # 核心架构与技术实现说明
├── internal/
│   ├── account/            # DPAPI 加密账号库、分组管理与用户偏好持久化
│   ├── api/                # SSE 事件流发布订阅中心
│   ├── flashhost/          # 纯 Go Win32 COM 免注册 Flash 19 宿主、ScaleGuard、字体/变速/防降频 IAT Hook
│   ├── protocol/           # 多渠道配置、本地 127.0.0.1 被动 HTTP/TCP 透明桥接与 RoomTracker
│   ├── runtime/            # 标准/便携目录解析与 Flash OCX 校验引导
│   ├── shell/              # 主窗口、WebView2 登录与外壳、置顶辅助参考线、本地 HTTP API、进程调度
│   ├── version/            # 版本号读取与比对工具
│   ├── winres/             # 多尺寸圆角图标与 Windows COFF .syso 构建器
│   └── worker/             # 隔离游戏子进程、Job Object、无锁共享内存控制块
└── web/                    # Vue 3 + TypeScript + Tailwind CSS v4 工作台前端
```

---

## 免责声明与开源协议

- 本项目仅提供《弹弹堂经典服》个人桌面容器管理、画面适配、本地协议只读解析及常用游玩辅助功能，与游戏官方运营方无任何隶属关系。
- 本项目完全免费且基于 [MIT License](LICENSE) 开源；请使用者遵守所在区服的用户协议，合理使用并自行承担相关风险。
