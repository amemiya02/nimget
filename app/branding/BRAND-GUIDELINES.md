# NimGet — 品牌标识与图标使用规范（精简版）

> 面向开发者、贡献者与合作方的一页式视觉规范。所有正式源文件均位于 `app/branding/`。

## 1. 标志核心与版本体系

- **核心创意（Dock Folio · 落页舱）**：由右上 45° 切角文档演化而来的建筑感文件楔块，沿一道锐利 45° 负空间 V 形切槽精准落入底部基座，象征 NimGet 高速下载并经校验原子落盘（`fsync`）的可靠体验。
- **标志组成**：
  - **应用图标（带底板）**：`app/branding/nimget.svg`（1024 × 1024），用于 macOS Dock、Windows 任务栏、安装器、桌面侧边栏与浏览器扩展。
  - **菜单栏单色模板**：`app/branding/tray-template.svg`（纯黑 Alpha 轮廓，放宽负空间切槽），用于 macOS 状态栏模板图标（`app/icons/tray-template.png`）。
  - **独立图形与组合锁死版本**（`app/branding/kit/`）：
    - `masters/`：全彩、深色模式、反白光学减细版、16 px 小尺寸光学切版及全套矢量主文件（零 `<text>`、零描边、零滤镜）。
    - `symbol/`：单色黑、光学减细反白、单色宝石青、方形头像、Favicon 及全套 PWA/Web 图标（含 `favicon.ico`、`site.webmanifest`、`head-snippet.html`）。
    - `horizontal/`：横版主组合（浅色全彩、深色模式、纯黑、纯白、单色青，含 1200 px 透明 PNG）。
    - `stacked/`：竖版居中组合（含 600 px 透明 PNG）。
    - `wordmark/`：定制矢量字标（`i` 字母顶部保留与图形同源的 45° 切角细节）。
- **屏幕与印刷区分**：网页、文档与应用内统一使用 `SVG` 或透明 `PNG`（RGB）；如需实体印刷、贴纸或周边制作，请由矢量 `SVG` 主文件转出 CMYK / 专色 `PDF`，切勿直接将屏幕 PNG 送印。

## 2. 安全留白（Clear Space）

- 标志四周至少保留 **`1 × c`** 的安全净空区域，其中 **`c`** 为标志右上角 45° 切角边长（在 256 基准画布上为 60 单位，约等于图形总高度的 30%）。
- 留白随标志等比缩放，任何文字、边框或其他图标不得侵入此区域。

## 3. 最小使用尺寸

| 版本 | 屏幕最小尺寸 | 印刷最小尺寸 | 说明 |
| --- | --- | --- | --- |
| 横版主组合 | 宽度 ≥ 96 px | 宽度 ≥ 25 mm | 低于此尺寸请切换为独立图形 |
| 竖版组合 | 宽度 ≥ 72 px | 宽度 ≥ 20 mm | 适合方形封面与社交头图 |
| 独立图形 / 应用图标 | 16 px × 16 px | 6 mm × 6 mm | ≤ 32 px 场景必须使用小尺寸优化版（`nimget-app-icon-small.svg` / `nimget-symbol-small.svg`） |

## 4. 品牌色板

### 主色与辅助色

| 色彩名称 | HEX | RGB | CMYK（整数参考） | Pantone（近似） | 使用场景 |
| --- | --- | --- | --- | --- | --- |
| **Jewel Teal（宝石青）** | `#0D7A6B` | `13, 122, 107` | `89 0 12 52` | `3292 C` / `7717 C` | 主品牌色、应用图标底板、全彩图形上部主体、浅色 UI 主强调色 |
| **Luminous Teal（深色主青）** | `#179E8B` | `23, 158, 139` | `85 0 12 38` | `7473 C` | 深色背景下的全彩图形上部主体、深色模式高对比强调 |
| **Signal Mint（信号薄荷）** | `#80E5D3` | `128, 229, 211` | `44 0 8 10` | `3242 C` | 宝石青底板应用图标的底部基座高光（与 `#0D7A6B` 对比度 ≥ 3.5:1） |
| **Obsidian Ink（黑曜墨）** | `#181715` | `24, 23, 21` | `0 4 13 91` | `Black 6 C` | 浅色字标、浅色独立图形基座、纯单色黑稿 |

### 中性背景色

| 色彩名称 | HEX | RGB | 用途 |
| --- | --- | --- | --- |
| **Warm Stone（暖石浅底）** | `#F9F8F6` | `249, 248, 246` | 桌面端日间画布与文档浅色展示底 |
| **Obsidian Dark（黑曜深底）** | `#151619` | `21, 22, 25` | 桌面端夜间画布与深色组合展示底 |
| **Off-White Ink（柔白字色）** | `#EEF0F3` | `238, 240, 243` | 深色模式字标与基座 |

*(注：Pantone 色号为近似换算参考，正式专色印刷前请对照实体色卡打样确认。)*

### 推荐背景搭配
- 浅色 / 暖石背景：使用全彩主版（`nimget-horizontal-color.svg` / `nimget-symbol-color.svg`）或单色黑曜墨版。
- 深色 / 黑曜背景：使用深色模式版（`nimget-horizontal-dark.svg`）或光学减细纯白版（`nimget-symbol-white.svg`）。
- 宝石青底板 / 复杂背景与照片：使用带底板的应用图标（`nimget.svg`）或在纯净区域使用纯白反白版。

## 5. 字体规范

- **标志字标**：`NimGet` 字标为纯手绘定制几何矢量路径（包含 `i` 顶部的 45° 切角特征），所有成品 SVG 已完全轮廓化，无外部字体依赖。**切勿用系统字体重新敲打替代标志字标。**
- **界面与文档正文字体**：沿用项目既有字体栈（`Geist Variable` / `Segoe UI Variable` / `-apple-system` / `PingFang SC` / `Microsoft YaHei UI`，代码与数值使用 `SF Mono` / `Cascadia Mono` / `ui-monospace`）。Geist 遵循 SIL Open Font License (OFL)，可安全用于开源与商业分发。

## 6. 使用禁忌（Don'ts）

- 禁止拉伸、压扁、倾斜或旋转标志。
- 禁止随意更换色板之外的配色，禁止为标志添加投影、描边、外发光或杂乱渐变。
- 禁止擅自拆分、重排或修改横版/竖版组合中图形与字标的相对比例和间距。
- 禁止在复杂花哨的背景图上直接放置无底板的浅色/深色标志。
- 禁止在 ≤ 32 px 场景下直接缩小常规精细稿而忽略小尺寸优化版。

## 7. 交付与技术核对备忘

- **工艺与光学修正**：
  - 所有几何角度严格锁定 `0° / 45° / 90°`，`svg_audit.py` 全部主文件零告警（100/100 符号与组合稿，99/100 带底板应用图标）。
  - 反白版本（`nimget-symbol-white.svg` 及应用图标内白稿）已做光学减细与切槽加宽处理，抵消深底白字的辐射膨胀（irradiation）效应。
  - 小尺寸版本（`nimget-symbol-small.svg` / `nimget-app-icon-small.svg` / `tray-template.svg`）已放宽 V 形切槽至 44–48 单位，保证 16 px 浏览器扩展与 macOS 菜单栏清晰可辨。
- **同步更新的仓库资产**：
  - 矢量源：`app/branding/nimget.svg`、`app/branding/tray-template.svg`、`app/branding/kit/**`
  - 桌面与安装包：`app/build/appicon.png`（1024 px）、`app/build/windows/icon.ico`（6 尺寸 32 位 BMP-DIB）、`app/build/darwin/icons.icns`（16–1024 px PNG 块）、`app/frontend/public/nimget.png`（64 px）、`app/icons/tray.png`（32 px）、`app/icons/tray-template.png`（88 px）
  - 浏览器扩展：`extension/icons/icon-{16,32,48,128}.png`
- **上线前待办**：本套标志已排查主流开发者工具与内置图标库，但仍建议在对外大规模品牌注册前完成正式商标检索与以图搜图查重。
