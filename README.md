<p align="center">
  <img src="./web/public/favicon.svg" alt="Denova 图标" width="76" height="76">
</p>

<p align="center">
  <strong>Denova 是一个面向小说写作与 AI 角色扮演游戏的一体化 AI 创作平台，内置 AI Agents、Skills、SubAgent 协作、自动化、图像生成与项目版本管理</strong>
</p>

<p align="center">
  <a href="README.en.md">English</a> | 中文 | <a href="https://alfredxw.github.io/denova/zh-CN/">官网</a>
</p>

<p align="center">
  <a href="https://discord.gg/BM6dRmyvvZ"><img src="https://img.shields.io/badge/Discord-5865F2?logo=discord&logoColor=white" alt="加入 Denova Discord" /></a>
  <a href="https://github.com/alfredxw/denova/releases"><img alt="Release" src="https://img.shields.io/github/v/release/alfredxw/denova?style=flat-square"></a>
  <a href="./LICENSE"><img alt="License" src="https://img.shields.io/github/license/alfredxw/denova?style=flat-square"></a>
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26.9%2B-00ADD8?style=flat-square&logo=go&logoColor=white">
  <img alt="Node.js" src="https://img.shields.io/badge/Node.js-22.13%2B-5FA04E?style=flat-square&logo=nodedotjs&logoColor=white">
</p>

<p align="center">
当前版本：<strong>v0.9.0</strong>（2026-12-07） · Beta · <a href="https://github.com/alfredxw/denova/releases">下载最新版本</a>
</p>

![Denova 写作](./img/ide.png)

<details>
<summary>查看更多界面截图</summary>

### 游戏

![Denova 游戏](./img/interactive.png)

### 资料库

![Denova 资料库](./img/setting.png)

### 创作方案

![Denova 创作方案](./img/story-teller.png)

### 修改审阅

![Denova 修改审阅](./img/review.png)

### 工作台

![Denova 工作台](./img/workspace.png)

支持局域网连接、手机自适应布局和 PWA 应用。

<img src="./img/mobile.png" alt="Denova 手机布局" width="360">

</details>

## 为什么选择 Denova

Denova 把小说写作、互动故事、结构化资料库、AI Agent、图像生成、自动化和本地版本管理放进同一个工作区，适合需要长期维护设定、反复修改并持续积累内容的创作项目。

你可以从一个灵感开始新书，导入已有小说继续创作，也可以使用角色卡和资料库搭建可分支的文字冒险。Agent 能读取项目内容、调用工具并修改文件，所有重要变更仍可检查、撤销和恢复。

## 核心能力

- **小说写作**：Markdown 文档与源码编辑、多文档 Tab、查找替换、大纲与章节细纲、进度追踪、正文评论、修改审阅和现有小说导入。
- **创作 Agent**：支持 Native、Codex、Claude Code、Grok Build 和 Antigravity CLI，结合当前选区、项目文件和资料库进行创作；图片、SubAgent 和 Goal 等能力按运行时提供，支持多会话和任务暂停恢复。详见 [CLI 运行时](docs/cli-runtimes.md)。
- **互动游戏**：通过玩家输入推进故事，支持剧情分支、故事线切换、行动建议、角色与世界状态、规则检定、剧情规划和语音朗读；可用资料库背景与角色差分编排舞台演出，并随故事分支保存。
- **资料库**：通过自定义分类、文档式索引、@ 引用和反向引用组织设定，检索作品文件与指定故事分支中的正文提及，按组为写作与游戏 Agent 提供上下文；资料支持多图、音频与封面管理。
- **创作方案与 Skills**：复用叙事风格、图像风格和规则等创作配置，通过 Skills 扩展 Agent 工作流；内置网文创作 Skill，覆盖构思、大纲、场景与改稿。
- **资源中心**：发现、预览并按需导入创作方案、Skills、资料、插件和游戏；支持组合导出、来源追踪、更新审阅与备份恢复。
- **插件与游戏扩展**：安装并管理插件与自定义游戏；插件可提供 Agent 工具、直接操作命令和独立面板，游戏可自定义界面、玩法与存档；工作台支持创建、构建、隔离预览和导出。
- **图像创作**：生成书籍封面、章节插画、游戏背景与角色素材，并在界面中预览、关联资料和管理结果。
- **版本与恢复**：保存本地版本、查看差异、恢复历史文件，并审阅或撤销 Agent 对工作区的修改。
- **自动化**：按计划运行审阅、续写和自定义创作任务。
- **跨平台体验**：支持中文与英文、浅色与深色主题、Windows / macOS / Linux、远程访问和添加到手机主屏幕，提供应用内更新与安装包上传更新。

## 写作与游戏

写作和游戏是工作台中并列的一级入口。写作侧重构思、设定、大纲、章节和进度；游戏侧重玩家行动、剧情分支、角色状态和故事线推进。

资料库、创作方案、Skills 和版本管理由两类流程共享；章节进度和游戏状态则各自独立，避免一个入口的临时状态干扰另一个入口。

## 快速开始

[![在线试用 Denova 小说与角色扮演创作工作台](https://socialistic.ai/api/embed/denova-b35399?lang=zh)](https://socialistic.ai/zh/skill/denova-b35399?utm_source=github&utm_medium=readme&utm_campaign=20261213-chinese-novel-gen-skill-authors&utm_content=badge)

想先不安装客户端或配置本地模型与 CLI 运行时，直接体验「资料库 + 创作 Agent」写作流程，可以先[在线试用 Denova 小说与角色扮演创作工作台](https://socialistic.ai/zh/skill/denova-b35399?utm_source=github&utm_medium=readme&utm_campaign=20261213-chinese-novel-gen-skill-authors&utm_content=hyperlink)，确认顺手后再按下方步骤安装到本地。

### 安装发布版

**Denova Desktop · 桌面版（推荐）**：安装后直接打开。

| 系统 | 下载 |
| --- | --- |
| macOS Apple Silicon | [下载 DMG](https://github.com/alfredxw/denova/releases/download/v0.9.0/denova-desktop-v0.9.0-macos-arm64.dmg) |
| Windows x64 | [下载 EXE 安装器](https://github.com/alfredxw/denova/releases/download/v0.9.0/denova-desktop-v0.9.0-windows-x64-setup.exe) |

macOS 打开 DMG，将 Denova 拖入 Applications；Windows 运行安装器。桌面版不提供 macOS Intel 或 Linux 包。[桌面构建说明](docs/desktop-distribution.md)介绍源码打包。

macOS 需要 13 或更新版本。Windows 11 和绝大多数 Windows 10 已有 WebView2；仅缺少该运行时的设备需要安装 [Microsoft WebView2 Runtime](https://developer.microsoft.com/en-us/microsoft-edge/webview2/#download)。

v0.7.0、v0.7.1 桌面版需手动安装本版一次，以切换自动更新通道；v0.7.2 及之后版本可自动升级。如果旧版无法启动，直接安装本版并选择原数据目录即可。v0.7.1 及之后的 WebUI 可继续自动升级。

当前桌面 Beta 未做 Apple Developer ID 签名、公证或 Windows 代码签名，首次打开可能需要在系统安全设置中允许运行；桌面自动更新仍校验更新包签名。

<details>
<summary>Denova WebUI · 浏览器版</summary>

在本机或服务器运行下载的程序，再通过浏览器访问。WebUI 需要下载运行，不是在线托管网站。

| 系统 | 下载 |
| --- | --- |
| macOS Apple Silicon | [tar.gz](https://github.com/alfredxw/denova/releases/download/v0.9.0/denova-webui-v0.9.0-macos-arm64.tar.gz) |
| macOS Intel | [tar.gz](https://github.com/alfredxw/denova/releases/download/v0.9.0/denova-webui-v0.9.0-macos-x64.tar.gz) |
| Windows x64 | [zip](https://github.com/alfredxw/denova/releases/download/v0.9.0/denova-webui-v0.9.0-windows-x64.zip) |
| Linux x64 | [tar.gz](https://github.com/alfredxw/denova/releases/download/v0.9.0/denova-webui-v0.9.0-linux-x64.tar.gz) |
| Linux ARM64 | [tar.gz](https://github.com/alfredxw/denova/releases/download/v0.9.0/denova-webui-v0.9.0-linux-arm64.tar.gz) |

macOS 和 Linux 可以使用一键安装脚本：

```bash
curl -fsSL https://raw.githubusercontent.com/alfredxw/denova/v0.9.0/scripts/install.sh | sh
```

安装后运行 `denova`；手动下载的包解压后运行 `denova`，Windows 运行 `denova.exe`。

</details>

稳定使用建议选择 [Release](https://github.com/alfredxw/denova/releases/latest)；`master` 分支可能包含尚未发布的改动。

### 第一次使用

1. 按启动引导添加语言模型的 API Key 和模型名。
2. 创建或导入一本书，也可以直接打开已有项目目录。
3. 从「写作」开始创作，或从「游戏」创建一条互动故事线；需要生成图片时再配置图像模型。

### 从源码运行

需要 Go 1.26.9+、Node.js 22.13+、pnpm、ripgrep 和 Bash。Windows 请在 Git Bash 或 WSL 中运行以下命令。

```bash
git clone https://github.com/alfredxw/denova.git
cd denova
corepack enable
./scripts/bootstrap.sh
```

默认地址：

- 前端：`http://localhost:7788`
- 后端：`http://localhost:7789`

## 模型与配置

推荐在设置页完成模型配置：先添加服务商连接，再选择或填写模型并测试连接。同一连接可以复用于多个模型。语言模型支持内置服务商和自定义兼容端点；图像模型支持 OpenAI、xAI/Grok、火山引擎 Seedream、Google Gemini Image、ComfyUI Workflow 和自定义端点。

Google Gemini 文本模型可在连接的协议选项中选择「Gemini 原生协议」，使用原生工具调用、图片输入与推理续接；已有 OpenAI 兼容连接保持原协议。

可在设置中添加可选决策模型，用于游戏舞台素材选择、资料库语义分类和自动化语义触发；不确定或服务不可用时由语言模型兜底。

## 远程访问与手机使用

在 **设置 → 访问** 中开启局域网访问、设置用户名和密码并重启后，其他设备可以使用页面显示的地址登录 Denova。本机还可生成 5 分钟有效的一次性登录二维码及链接，同一局域网内的手机扫码即可登录，也可复制链接到其他设备打开。浏览器会保持登录 30 天，刷新或服务重启无需重新输入密码；可在设置中退出登录。手机浏览器可以将页面添加到主屏幕。

从源码运行时，二维码和连接链接使用后端端口提供的 `web/dist` 构建产物。首次使用或更新前端后，执行 `pnpm --dir web build` 并重启后端；本机 Vite 热更新入口可继续用于开发。

通过公网或域名部署时，请使用 Caddy、Nginx 等反向代理提供 HTTPS，避免明文传输登录凭据。

## 使用统计

正式发布版本首次启动会说明使用统计，告知确认后才开始采集，默认开启，可在「设置 → 常规」随时关闭。PostHog 收到的固定字段包括活跃、功能使用、留存、版本、平台、执行结果、毫秒耗时、错误分类、HTTP 状态码以及主题和语言变更，不包含正文、提示词、AI 回答、图片、项目名称、文件路径、密钥或原始错误文本。随机本地标识用于关联留存，云端会接触连接 IP。源码和开发版本不发送统计；完整口径与字段见 [使用统计说明](./docs/analytics.md)。

## 开发

贡献代码前请先阅读 [CONTRIBUTING.md](./CONTRIBUTING.md)。常用命令：

```bash
./scripts/bootstrap.sh fe
./scripts/bootstrap.sh be
./scripts/build.sh
```

## 欢迎交流

Denova 仍在快速迭代中，欢迎反馈问题、分享用法或讨论创作工作流。

[Discord 社区](https://discord.gg/BM6dRmyvvZ)

<p align="center">
  <img src="./img/wechat.jpeg" alt="微信交流" width="240">
</p>

## 赞助项目

> 给项目冲点 token，帮助 Denova 持续迭代和开源。感谢你的支持！

<p align="center">
  <img src="./img/donate.png" alt="捐赠" width="240">
</p>

## License

[Apache-2.0](./LICENSE)
