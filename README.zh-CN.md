<p align="center">
  <img src="app/build/appicon.png" alt="NimGet 图标" width="92">
</p>

<h1 align="center">NimGet</h1>

<p align="center">
  适用于 Windows 和 macOS 的高速开源下载管理器，支持断点续传；命令行工具与后台队列服务同样支持 Linux。
</p>

<p align="center">
  <a href="https://github.com/amemiya02/nimget/releases/latest"><img src="https://img.shields.io/badge/version-v1.5.0-0d7a6b" alt="版本 v1.5.0"></a>
  <a href="https://github.com/amemiya02/nimget/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/amemiya02/nimget/ci.yml?branch=main&label=CI" alt="main 分支 CI 状态"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white" alt="Go 1.27+"></a>
  <img src="https://img.shields.io/badge/platforms-Windows%20%7C%20macOS%20%7C%20Linux-555" alt="支持 Windows、macOS 和 Linux">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="Apache-2.0 许可证"></a>
</p>

<p align="center">
  <a href="https://github.com/amemiya02/nimget/releases/latest"><strong>下载安装包</strong></a>
  · <a href="#性能基准">性能基准</a>
  · <a href="#测试与验证结果">测试结果</a>
  · <a href="#命令行使用">命令行</a>
  · <a href="docs/usage.md">使用文档</a>
</p>

<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/nimget-desktop-dark-zh.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/nimget-desktop-zh.png">
    <img src="docs/assets/nimget-desktop-zh.png" alt="NimGet 桌面下载队列预览，展示下载中、已暂停、排队和已完成任务" width="100%">
  </picture>
</p>

<p align="center"><sub>桌面端浅色与深色模式预览（自动随 GitHub 外观切换）。可在「设置」中切换标准或紧凑列表密度。</sub></p>

## 主要能力

- 单个 HTTP(S) 文件最多拆分为 32 个并发连接，空闲连接会自动分担慢连接的剩余分片；崩溃或重启后可从已校验的断点继续下载。
- 基于 SQLite 持久化队列，支持任务优先级、单主机连接数上限、全局与单任务限速、定时下载规则以及数千任务下的批量操作。
- 支持公开的 BitTorrent v1、v2 与混合磁力链接（含并发分片校验），以及 AES-128-CBC 加密 HLS 流的顺序直写与可选 FFmpeg 转 MP4（[支持的下载类型](docs/usage.md)）。
- 提供 Chrome / Edge Manifest V3 配套扩展，支持手动发送链接、可选自动接管浏览器下载以及携带当前网站会话（[浏览器接管说明](docs/browser-handoff.md)）。
- 同一套下载引擎既可作为独立命令行工具（`nimget download`）直接运行，也可启动无界面后台队列服务（`nimget service`），CLI 不依赖桌面运行库。

<details>
<summary>浏览器配套扩展预览</summary>
<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/nimget-extension-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/nimget-extension.png">
    <img src="docs/assets/nimget-extension.png" alt="NimGet 浏览器扩展弹窗，展示连接状态与自动接管排除规则" width="336">
  </picture>
</p>
</details>

## 性能基准

### 主流下载器对比（macOS，Apple M4 Pro）

使用 `tools/bench -suite -gate` 在本地回环环境测试：各客户端轮换交替执行、清除代理环境变量、记录操作系统统计的 CPU 时间与峰值常驻内存（RSS），每轮均验证输出文件的 SHA-256。参测客户端为 NimGet v1.5.0、NimGet v1.4.11（`4d87dd1`）、curl 8.14.1、GNU Wget 1.25.0 与 yt-dlp 2026.08.19（主机安装 `aria2c`、`axel` 或 `wget2` 时会自动纳入测试）。

| 测试场景 | NimGet v1.5.0 | NimGet v1.4.11 | curl (1) | wget (1) | yt-dlp |
| --- | ---: | ---: | ---: | ---: | ---: |
| 单连接限速 CDN（32 MiB，4 MiB/s/连接，15 ms 延迟） | **0.59 秒**（53.8 MiB/s） | 0.60 秒（53.5 MiB/s） | 8.01 秒（4.0 MiB/s） | 8.01 秒（4.0 MiB/s） | 8.56 秒（3.7 MiB/s） |
| 慢尾边缘连接（32 MiB，其中 1 条流限速 0.5 MiB/s） | **3.94 秒**（8.1 MiB/s） | 3.95 秒（8.1 MiB/s） | 8.02 秒（4.0 MiB/s） | 8.02 秒（4.0 MiB/s） | 8.46 秒（3.8 MiB/s） |
| 不限速回环传输（512 MiB，NimGet 含完整 `fsync`） | **0.26 秒**（1,979 MiB/s） | 0.28 秒（1,820 MiB/s） | 0.33 秒（1,571 MiB/s） | 0.14 秒（3,565 MiB/s）\* | 0.54 秒（943 MiB/s） |
| 不支持 Range 的单流回退（128 MiB，7 轮中位数） | **0.06 秒**（2,256 MiB/s） | 0.06 秒（2,316 MiB/s） | 0.08 秒（1,527 MiB/s） | 0.04 秒（3,309 MiB/s）\* | 0.40 秒（317 MiB/s） |
| AES-128-CBC 加密 HLS（64 x 256 KiB MPEG-TS，8 并发） | **0.06 秒**（270 MiB/s） | 0.09 秒（185 MiB/s） | 不适用 | 不适用 | 0.60 秒（26.7 MiB/s） |

- 在单连接限速 CDN 场景下，NimGet 速度达到 curl 与 wget 的 13.5 倍；折合 1 Gbps 带宽下仅占 0.27 核 CPU（curl 为 0.49 核，yt-dlp 为 2.00 核）。
- 在 512 MiB 不限速基准中，NimGet 折合 1 Gbps 仅占 0.04 核 CPU（门禁上限 1.0 核），峰值 RSS 为 34.8 MB（门禁上限 100 MB）。
- 在 AES-128-CBC 加密 HLS 场景下，NimGet 顺序滑动窗口直写比 v1.4.11 快 1.46 倍，比 yt-dlp 快 10.1 倍；CPU 占用仅为 yt-dlp 的 1/16（0.29 核对比 4.61 核），峰值内存减半（38.4 MB 对比 76.5 MB）。
- \*`wget` 与 `curl` 退出前不调用 `fsync()`；NimGet 在重命名落盘前会对文件及父目录执行持久化同步。

### Windows 11 上与 aria2、curl 的对比

在 Windows 11（Intel Core i9-13900H、NTFS SSD，每项 5 轮轮换测试）的两组本地回环基准中，NimGet 全部领先。512 MiB 不限速场景下，吞吐量达到 aria2 的 3.2 倍、Windows curl 的 4.9 倍：

| Windows 11 回环测试 | NimGet | Windows curl | aria2 |
| --- | ---: | ---: | ---: |
| 512 MiB 不限速（NimGet 8 连接，aria2 16 连接） | **1.24 秒** | 6.14 秒 | 3.97 秒 |
| 64 MiB，4 MiB/s/连接，350 ms 延迟（各 6 连接） | **3.52 秒** | 16.39 秒 | 4.11 秒 |

公网实际下载速度取决于源站和网络条件。完整测试方法、Windows 数据及复现命令见 [docs/http-benchmarks.md](docs/http-benchmarks.md)。

### 队列、引擎与前端微基准（v1.4.11 对比 v1.5.0）

| 核心路径 | v1.4.11 | v1.5.0 | 提升倍数 |
| --- | ---: | ---: | ---: |
| 待处理任务检查（`HasPending`，2,000 任务） | 3,254,721 ns（37,856 次分配） | 17.6 ns（0 次分配） | 184,822x |
| 队列调度扫描（`schedule`，2,000 任务） | 6,137 ns（62 次分配） | 14.9 ns（0 次分配） | 411x |
| 孤立任务恢复扫描（`requeueOrphans`，2,000 任务） | 4,393 ns（62 次分配） | 14.7 ns（0 次分配） | 299x |
| 队列快照读取（`List`，2,000 任务） | 3.25 ms（37,856 次分配） | 59.2 us（2 次分配） | 54.9x |
| 重名目标路径分配（12,000+ 次冲突，含 SQLite 写入） | 2.59 ms（23,077 次分配） | 102 us（275 次分配） | 25.4x |
| 无上限限速器热路径（16 MiB，8 并发） | 329 us | 3.02 us | 109x |
| 磁力目录并发校验（16 MiB） | 11.81 ms（1.42 GB/s） | 1.16 ms（14.47 GB/s） | 10.2x |
| 前端队列批量事件合并（500 事件，10,000 任务） | 261.0 ms | 0.135 ms | 1,933x |
| 前端筛选视图切换（500 次切换，10,000 任务） | 8.28 ms | 0.014 ms | 591x |

## 测试与验证结果

每次发布前均覆盖 Go 核心引擎、Wails 桌面宿主、浏览器扩展、React 前端以及主流下载器集成基准：

| 测试套件 | 运行命令 | 结果 |
| --- | --- | --- |
| Go 核心、CLI 与 32 组随机属性测试 | `go vet ./... && go test -race ./...` | 全部通过（20+ 个包，开启竞态检测） |
| Wails 桌面宿主（`app/`） | `cd app && go vet -tags production ./... && go test ./...` | 全部通过 |
| 浏览器扩展单元与属性测试 | `node --test tests/extension/*.test.mjs` | 29/29 通过 |
| 桌面前端端到端与属性测试 | `cd app/frontend && npm run build && npx playwright test` | 56/56 通过 |
| 2,000 任务实时进度 UI 压测 | `NIMGET_QUEUE_FIXTURE=... npx playwright test tests/large-queue-benchmark.spec.ts` | 通过（首屏 209 ms，0 次长任务，128 次实时更新总脚本耗时 201 ms） |
| 主流下载器基准集成测试 | `go test -race -count=1 ./tools/bench` | 6/6 通过（SHA-256 一致性与 CPU/RSS 门禁） |
| CLI 无桌面依赖隔离检查 | `go list -deps ./cmd/nimget \| grep -i wails` | 通过（CLI 不引入 Wails） |

覆盖 Go（`internal/proptest`）、扩展与 Playwright 的 42 组自动化属性测试锁定了所有历史缺陷边界，包括 Windows 保留设备名清洗、悬空符号链接目录逃逸、AES-128-CBC 流式块对齐、多值 `Content-Encoding`、cURL 引号解析与请求头注入拦截、含特殊字符的 SQLite URI 路径，以及系统密钥链不可用时手动代理的 fail-closed 启动行为。

## Windows 安装

从[最新发行版](https://github.com/amemiya02/nimget/releases/latest)下载 x64 安装程序和 `SHA256SUMS.txt`。NimGet 支持安装了 WebView2 Runtime 的 Windows 10 和 11，校验步骤见 [Windows 安装指南](docs/windows-installer.md)。

## macOS 安装

从[最新发行版](https://github.com/amemiya02/nimget/releases/latest)下载通用 DMG 和 `SHA256SUMS-macos.txt`。支持运行 macOS 13 或更高版本的 Apple 芯片与 Intel Mac。

运行 `shasum -a 256 NimGet-*.dmg` 核对校验和后打开镜像，将 NimGet 拖入「应用程序」。如 macOS 拦截首次运行的临时签名应用，可在 **系统设置 -> 隐私与安全性** 中选择 **仍要打开**。

## 快速开始

1. 打开 NimGet，点击 **新建下载**（`Cmd+N` 或 `Ctrl+N`），粘贴 HTTP(S) 链接、批量模式（如 `img[001-120].jpg`）、磁力链接或浏览器的「复制为 cURL」命令。
2. 如需在 Chrome 或 Edge 中接管下载，从同一发行版下载 Chromium 扩展 ZIP，并按[浏览器配对指南](docs/browser-pairing.md)完成配对。
3. 点击侧栏的 **检查更新** 查看新版本；NimGet 会在安装包加入已完成列表前自动校验校验和。

## 命令行使用

可在任意终端直接下载单个文件，或管理后台队列：

```sh
# 直接多连接下载（无需启动后台服务）
nimget download --connections 16 https://example.com/archive.tar.zst ./archive.tar.zst

# 启动无界面后台队列服务并操作任务
nimget service
nimget add https://example.com/archive.tar.zst
nimget list
```

桌面应用运行时，上述客户端命令同样可以直接控制桌面队列。

## 从源码构建

在 Windows、macOS 或 Linux 上构建命令行工具需要 Git 和 Go 1.27 或更高版本：

```sh
git clone https://github.com/amemiya02/nimget.git
cd nimget
go build -o nimget ./cmd/nimget
./nimget download https://github.com/amemiya02/nimget/releases/latest/download/SHA256SUMS.txt ./nimget-checksums.txt
```

构建桌面端还需要 Node.js 22.12 或更高版本，以及 [docs/source.md](docs/source.md) 中列出的平台依赖：

```sh
cd app/frontend
npm ci
npm run build
cd ..
go run .
```

## 参与贡献

请依次运行根目录的 `go test -race ./...`、`app/` 目录的 `go test ./...`、`node --test tests/extension/*.test.mjs` 以及 `app/frontend/` 下的 `npx playwright test`。开发环境见 [docs/source.md](docs/source.md)，桌面手动验证步骤见 [docs/desktop-checklist.md](docs/desktop-checklist.md)，下载引擎与架构设计见 [DESIGN.md](DESIGN.md)。

## 许可证

采用 [Apache-2.0](LICENSE) 许可证。第三方声明见 [NOTICE](NOTICE)。
