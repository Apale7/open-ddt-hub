# Open DDT Hub — 开发者与 AI 协作规范

## 1. 核心架构与工程原则

- **纯 Go + 内嵌前端**：全仓为纯 Go（`CGO_ENABLED=0`）Windows 桌面应用 + `web/` 内嵌 Vue 3 工作台（通过 `go:embed` 编入单一 `OpenDDTHub.exe`）。
- **零外部重型依赖**：不使用 CGO、不引入跨进程复杂插件框架，**严禁对构建产物使用 UPX 等加壳工具**（避免触发 Windows Defender 与主流安全软件误报）。
- **二进制与敏感文件红线**：严禁将 `.ocx` / `.exe` 二进制文件或包含本地用户数据的 `store.json` 提交进 Git 仓库。

---

## 2. 模块索引

| 路径 | 职责说明 |
| :--- | :--- |
| `cmd/ddthub` | 主程序统一入口，承载主壳 GUI 与 `--worker` 单账号隔离游戏子进程 |
| `cmd/genwinres` | 读取 `assets/icon.ico` 与版本号生成 `cmd/ddthub/rsrc_windows_amd64.syso` |
| `internal/flashhost` | 纯 Go Win32 COM 免注册 `Flash64_19_0_0_162.ocx` 宿主、5:3 `ScaleGuard`、GDI 字体抗锯齿、IAT 变速与三层后台防降频 Hook |
| `internal/protocol` | 多渠道配置（七道 / QQ 游戏 / 4399）、本地 `127.0.0.1` 被动 HTTP/TCP 透明桥接、滚动密钥还原与 `RoomTracker` 状态机 |
| `internal/shell` | Win32 主壳、WebView2 嵌入与多账号隔离登录页、参考线浮层、力度表窗口、WASAPI 音频控制、本地 HTTP/SSE 服务 |
| `internal/worker` | 游戏子进程主循环、Job Object 生命周期守护、stdin 载荷读取、256B SHM 共享内存状态同步与智能后台同步策略 |
| `internal/account` | Windows DPAPI 凭证加解密、分组与偏好持久化、标准/便携目录兼容 |
| `internal/runtime` | `Flash64_19_0_0_162.ocx` 本地发现、SHA-256 校验导入与运行目录解析 |
| `internal/winres` | 纯 Go COFF `.syso` 资源编译器（嵌入图标、VersionInfo 与 DPI Manifest） |
| `internal/version` | 语义化版本号管理与 Windows 四段式版本转换 |
| `web/` | Vue 3 + TypeScript + Tailwind CSS v4 桌面工作台界面 |

---

## 3. 开发与验证基线

1. 修改 `web/` 下前端代码后，必须执行 `pnpm --dir web build`（包含 `vue-tsc --noEmit` 类型检查并更新 `web/dist` 嵌入产物）。
2. 提交前必须在 Windows 下运行 `go test ./...` 确认全仓测试通过，并验证：
   ```powershell
   go run ./cmd/genwinres
   $env:CGO_ENABLED = "0"
   go build -trimpath -ldflags "-H=windowsgui -s -w" ./cmd/ddthub
   ```
3. 详细的免注册 Flash 宿主、5:3 缩放与协议桥接设计见 [docs/architecture.md](docs/architecture.md)。

---

## 4. CI/CD 发布流水线

- 仓库配置了 [.github/workflows/release.yml](.github/workflows/release.yml)：每次推送到 `main` 分支或推送 `v*` 版本标签时，GitHub Actions 会自动在 `windows-latest` 环境完成前端构建、Go 单元测试、`.syso` 资源注入与正式可执行文件打包，并依据 Git 提交记录自动生成结构化的**中文版更新日志**发布至 GitHub Release。
- 准备发布新的正式版本时，更新 `internal/version/version.go` 中的 `Version` 常量并推送对应 `vX.Y.Z` 标签即可。
