<p align="center">
  <img src="app/build/appicon.png" alt="NimGet 图标" width="92">
</p>

<h1 align="center">NimGet</h1>

<p align="center">
  适用于 Windows 和 macOS 的高速开源下载管理器，支持断点续传；命令行工具与后台队列服务同样支持 Linux。
</p>

<p align="center">
  <a href="https://github.com/amemiya02/nimget/releases/latest"><img src="https://img.shields.io/badge/version-v1.6.0-0d7a6b" alt="版本 v1.6.0"></a>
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
    <img src="docs/assets/nimget-desktop-zh.png" alt="NimGet 桌面下载队列，按下载中、排队中、失败、已暂停和已完成分组" width="100%">
  </picture>
</p>

<p align="center"><sub>桌面端浅色与深色模式预览（自动随 GitHub 外观切换）。</sub></p>

## 主要能力

- 单个 HTTP(S) 文件最多拆分为 32 个并发连接，空闲连接会自动分担慢连接的剩余分片；崩溃或重启后可从已校验的断点继续下载，网络中断后会自动重试。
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

以下为 2026 年 12 月 22 日运行 `tools/bench -suite` 五轮的中位数：本地回环环境，各客户端轮换交替执行，不使用代理，CPU 时间与峰值常驻内存（RSS）取自操作系统，每个输出文件均验证 SHA-256。参测客户端为 NimGet（最多 16 条连接）、curl 8.14.1、GNU Wget 1.25.0 与 yt-dlp 2026.08.19（安装 `aria2c`、`axel` 或 `wget2` 时会自动纳入测试）。

| 测试场景 | NimGet | curl (1) | wget (1) | yt-dlp |
| --- | ---: | ---: | ---: | ---: |
| 单连接限速 CDN（64 MiB，4 MiB/s/连接，15 ms 延迟） | **1.06 秒**（60.1 MiB/s） | 16.01 秒（4.0 MiB/s） | 16.02 秒（4.0 MiB/s） | 16.42 秒（3.9 MiB/s） |
| 慢尾边缘连接（64 MiB，其中 1 条流限速 0.5 MiB/s） | **4.44 秒**（14.4 MiB/s） | 16.01 秒（4.0 MiB/s） | 16.02 秒（4.0 MiB/s） | 16.42 秒（3.9 MiB/s） |
| 不限速回环传输（512 MiB） | 0.29 秒（1,789 MiB/s） | 0.37 秒（1,373 MiB/s）\* | **0.17 秒**（2,997 MiB/s）\* | 0.58 秒（889 MiB/s） |
| 不支持 Range 的单流回退（128 MiB） | 0.19 秒（675 MiB/s） | 0.09 秒（1,362 MiB/s）\* | **0.05 秒**（2,427 MiB/s）\* | 0.42 秒（308 MiB/s） |
| AES-128-CBC 加密 HLS（64 x 256 KiB MPEG-TS，8 并发） | **0.04 秒**（427 MiB/s） | 不适用 | 不适用 | 0.55 秒（29.1 MiB/s） |

- 在单连接限速 CDN 场景下，NimGet 的速度是 curl 与 wget 的 15 倍；折合 1 Gbps 带宽占用 0.21 核 CPU（curl 为 0.43 核，yt-dlp 为 0.98 核）。
- 在 512 MiB 传输中，折合 1 Gbps 占用 0.05 核 CPU，峰值 RSS 为 36.9 MB（门禁上限分别为 1.0 核与 100 MB）。
- 在加密 HLS 场景下，NimGet 比 yt-dlp 快 14.7 倍，CPU 时间为其 1/17，内存约为其一半（39.1 MB 对比 77.3 MB）。
- \*`curl` 与 `wget` 退出前不调用 `fsync()`。NimGet 会先同步文件及其所在目录，再让完成的文件以正式名称出现。

### Windows 11 上与 aria2、curl 的对比

在 Windows 11（Intel Core i9-13900H、NTFS SSD，每项 5 轮轮换测试）的两组本地回环基准中，NimGet 全部领先。512 MiB 不限速场景下，吞吐量达到 aria2 的 3.2 倍、Windows curl 的 4.9 倍：

| Windows 11 回环测试 | NimGet | Windows curl | aria2 |
| --- | ---: | ---: | ---: |
| 512 MiB 不限速（NimGet 8 连接，aria2 16 连接） | **1.24 秒** | 6.14 秒 | 3.97 秒 |
| 64 MiB，4 MiB/s/连接，350 ms 延迟（各 6 连接） | **3.52 秒** | 16.39 秒 | 4.11 秒 |

公网实际下载速度取决于源站和网络条件。完整测试方法、Windows 数据及复现命令见 [docs/http-benchmarks.md](docs/http-benchmarks.md)。

### 队列微基准

以下为在同一台机器上运行 `go test -run '^$' -bench . -benchmem ./internal/manager ./internal/magnet` 至少六次的中位数：

| 操作 | 实测开销 |
| --- | ---: |
| 读取队列（2,000 个下载） | 0.09 ms（1 次分配） |
| 向 2,000 个下载的队列添加一个下载，并写入 SQLite | 0.10 ms |
| 一次暂停或继续 100 个下载，并写入 SQLite | 0.74 ms |
| 校验 16 MiB 磁力下载数据 | 10.6 ms（1.48 GiB/s） |

## 测试与验证结果

每次发布前均覆盖 Go 核心引擎、Wails 桌面宿主、浏览器扩展、React 前端以及主流下载器集成基准：

| 测试套件 | 运行命令 |
| --- | --- |
| Go 核心与 CLI（开启竞态检测） | `go vet ./... && go test -race ./...` |
| Wails 桌面宿主（`app/`） | `cd app && go vet -tags production ./... && go test -tags production ./...` |
| 浏览器扩展 | `node --test tests/extension/*.test.mjs` |
| 在真实浏览器中测试桌面界面与扩展弹窗 | `cd app/frontend && npm run build && npx playwright test` |
| 2,000 任务实时进度 UI 压测 | `NIMGET_QUEUE_FIXTURE=... npx playwright test tests/large-queue-benchmark.spec.ts` |
| 主流下载器对比工具 | `go test -race -count=1 ./tools/bench` |
| CLI 无桌面依赖隔离检查 | `go list -deps ./cmd/nimget \| grep -i wails`（应无输出） |

Go（`internal/proptest`）、扩展与 Playwright 中的属性测试覆盖了示例测试难以想到的输入，包括 Windows 保留设备名清洗、悬空符号链接目录逃逸、AES-128-CBC 流式块对齐、多值 `Content-Encoding`、cURL 引号解析与请求头注入拦截、含特殊字符的 SQLite URI 路径，以及系统密钥链不可用时手动代理的 fail-closed 启动行为。

## Windows 安装

从[最新发行版](https://github.com/amemiya02/nimget/releases/latest)下载 x64 安装程序和 `SHA256SUMS.txt`。NimGet 支持安装了 WebView2 Runtime 的 Windows 10 和 11，校验步骤见 [Windows 安装指南](docs/windows-installer.md)。

## macOS 安装

从[最新发行版](https://github.com/amemiya02/nimget/releases/latest)下载通用 DMG 和 `SHA256SUMS-macos.txt`。支持运行 macOS 13 或更高版本的 Apple 芯片与 Intel Mac。

运行 `shasum -a 256 NimGet-*.dmg` 核对校验和后打开镜像，将 NimGet 拖入「应用程序」。如 macOS 拦截首次运行的临时签名应用，可在 **系统设置 -> 隐私与安全性** 中选择 **仍要打开**。

## 快速开始

1. 打开 NimGet，点击 **新建下载**（`Cmd+N` 或 `Ctrl+N`），粘贴 HTTP(S) 链接、批量模式（如 `img[001-120].jpg`）、磁力链接或浏览器的「复制为 cURL」命令。
2. 如需在 Chrome 或 Edge 中接管下载，从同一发行版下载 Chromium 扩展 ZIP，并按[浏览器配对指南](docs/browser-pairing.md)完成配对。
3. 在 **设置** 的 **通用** 页点击 **立即检查** 查看新版本；NimGet 会在安装包加入已完成列表前自动校验校验和。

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
