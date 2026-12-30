# Changelog

Denova 仅在此记录用户可感知的重大功能、重要不兼容或数据变更、安全更新，以及影响核心流程的关键修复。完整记录可查看 [Git history](https://github.com/alfredxw/denova/commits/master)。

Denova records major user-visible features, important compatibility or data changes, security updates, and fixes affecting core workflows. See [Git history](https://github.com/alfredxw/denova/commits/master) for the full history.

`Unreleased` 以最近一个已发布版本为基线，只描述升级用户最终可感知的净变化，不记录内部重构或未发布中间格式。

`Unreleased` describes the final user-visible changes since the latest release, excluding internal refactors and unpublished intermediate formats.

格式参考 [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)。

## [Unreleased]

### Brief / 简要说明

#### 中文

- 新增阿里云百炼 Token Plan 模型接入：图像生成支持 `qwen-image-3.0-pro` 与 `wan2.7-image-pro`，语音朗读支持 `qwen-audio-3.0-tts-plus`，决策模型支持 `decision-model`；设置页提供对应服务类型和模板。

#### English

- Adds Aliyun Bailian Token Plan model support: image generation for `qwen-image-3.0-pro` and `wan2.7-image-pro`, speech synthesis for `qwen-audio-3.0-tts-plus`, and the `decision-model` for decision tasks, with matching provider options and templates in settings.

## [v0.10.1] - 2026-12-30

### Brief / 简要说明

#### 中文

- 修复从 v0.9.0 升级后部分会话为空或历史不完整的问题。已升级到 v0.10.0 的用户请保留 `sessions.v0.9.0.bak` 备份目录。用 v0.10.1 打开受影响的项目时，应用会先备份当前数据库，再从该目录补回缺失历史，保留升级后新增的消息。无需删除 `sessions.db`。

#### English

- Fixed empty or incomplete conversations after upgrading from v0.9.0. If you already installed v0.10.0, keep the `sessions.v0.9.0.bak` directory. When you open an affected project, v0.10.1 backs up the current database and restores missing history from that directory while keeping newer messages. Leave `sessions.db` in place.

## [v0.10.0] - 2026-12-29

### Brief / 简要说明

#### 中文

- 新增聊天会话分支功能：支持在通用聊天与写作 Agent 中从任意已完成回复创建独立新会话分支，继承截至该回复的对话历史、模型上下文与关联产物，并与原会话完全隔离。
- 升级会话存储与自动化引擎：写作、对话、图像与自动化会话及其子 Agent 统一迁入 SQLite WAL（`sessions.db`）；简化自动化调度与投递机制，修复投递失败导致任务永久卡死、单个语义触发器异常阻塞同项目其余自动化的问题。升级打开 `v0.9.0` 数据时自动创建备份（`sessions.v0.9.0.bak`、`automations.v0.9.0.bak`）并完成前向迁移。
- 修复版本管理历史与恢复可靠性：超过 100 条自动快照时不再重写历史 Commit SHA 或误回收活跃回合检查点；将全量与选择性恢复统一为受管范围原子事务恢复，避免误删大体积资料/互动故事与被忽略文件，支持中途失败回滚、恢复前草稿冲刷确认、活跃游戏回合保护及恢复后目录与资料库同步（原地兼容 `v0.9.0` 版本库）。
- 增强桌面端退出、远程访问与弱网流式稳定性：桌面端退出自动冲刷草稿、提示未保存改动并有界关闭后端；加固反向代理鉴权边界、工具审批与外部运行时读取边界，稳定桌面局域网端口绑定，补充前端超时、Captive Portal 识别与中途 `401` 原地重登；修复原生 LLM 流式与生图/ComfyUI 缺少活性超时导致的假活僵死，支持 Gemini 原生 SSE 保活注释过滤与切换模型重放工具历史，并新增 `Rapid-MLX` 本地预设。
- 改善互动游戏、写作编辑器与自动上下文压缩：互动游戏支持保留分支父检查点，回合后生图与回合结算解耦并可取消；修复含 `U+FFFD` 的有效 UTF-8 小说导入乱码、自动保存冲突状态机与原子化小说导入；加固自动上下文压缩的动态预算、错误诊断、每轮次失败熔断与控制抢占同步。
- 全面优化启动、渲染与长会话性能：启用生产态前端构建与按需分包、设置与资源 ETag 条件缓存、流式渲染与编辑器增量装饰优化，以及故事日志和会话索引读取提速。

#### English

- Adds conversation branching in General Chat and Writing Agent: fork an independent conversation from any completed assistant reply, inheriting history, model context, and referenced artifacts up to that reply while keeping both threads isolated.
- Upgrades session storage and simplifies Automations: consolidates Writing, Chat, Image, Automation, and subagent sessions into SQLite WAL (`sessions.db`), and simplifies automation scheduling and delivery to prevent stuck failed runs and sibling trigger starvation. Opening `v0.9.0` data automatically creates backups (`sessions.v0.9.0.bak`, `automations.v0.9.0.bak`) and migrates forward.
- Hardens version history and restore reliability: preserves immutable snapshot SHAs and active Agent turn checkpoints beyond the 100-snapshot limit, and unifies full and selective restores into scoped atomic transactional restores with partial-failure rollback, pre-restore draft flushing, active Game turn guards, and Explorer/Lore refresh—while preserving unmanaged large media/stories and ignored files (in-place compatible with `v0.9.0` repositories).
- Improves Desktop shutdown, remote access, and streaming resilience: flushes drafts and confirms unsaved edits on bounded Desktop exit; hardens reverse-proxy auth, tool approval, and external runtime read boundaries; stabilizes Desktop LAN port binding and adds request timeouts, captive-portal detection, and in-place `401` re-auth; adds Native LLM and image/ComfyUI liveness timeouts, Gemini SSE keepalive filtering, Gemini switched-model tool replay, and a `Rapid-MLX` local preset.
- Refines Interactive Game, editor, and context compaction reliability: preserves Game branch parent checkpoints and decouples post-turn image generation with cancellation; fixes valid UTF-8 novel import containing `U+FFFD`, atomic novel import, and editor autosave/conflict handling; hardens automatic compaction budgets, error reporting, per-run failure fusing, and control preemption synchronization.
- Broad performance improvements across startup, rendering, and long sessions: enforces production frontend builds and isolated lazy chunks, adds conditional ETag caching and parallel warmup, and optimizes chat streaming, editor decorations, story journals, and session queries.

## [v0.9.0] - 2026-12-07

### Brief / 简要说明

#### 中文

- 新增资料实体透视（Lore Lens）：在写作编辑器与游戏正文中非破坏式高亮资料条目，支持悬停或点击速览卡片、可选关键词别名匹配与划词快速新建资料。
- 新增行内 AI 改写浮层：在写作、资料库和游戏正文中选中文本即可流式改写并对比采纳。
- 新增统一命令面板（`⌘K` / `Ctrl+K`）：跨写作、资料库、游戏与全局页面快速搜索、跳转和执行命令，支持最近访问排序。
- 写作工作台新增并排参考分屏，可对照查看章节、大纲与资料条目；支持在任意章节上/下方插入章节、删除自动顺延编号与手动重新编号（支持全书连续/分卷编号切换与自动备份），并支持按卷、章和大纲范围导出 TXT。
- 统一版本快照、Agent 回合检查点与批注审阅：每轮文件改动直接绑定至对话审阅卡片并支持按轮/按文件撤销（移除独立重做按钮），升级打开 `v0.8.0` 数据时自动备份并迁移待处理批注；新增提示词缓存写入 token 统计与流式中断恢复加固。
- 修复 Gemini 原生协议多轮工具调用重放空分片导致 HTTP 400、Antigravity CLI（`agy`）续接会话丢失 MCP 工具、Native 开启 Goal 后无法发送消息或检查上下文、Native 游戏跨协议重复重放与旧 `provider-continuation` 残留（自动备份并迁移 `v0.8.0` 故事日志），以及 macOS 桌面后端未使用登录 shell `PATH` 的问题。

#### English

- Adds Lore Entity Lens across the Writing editor and Game stage prose for non-destructive entity highlights, hover/click preview cards, optional keyword-alias matching, and quick-creating Lore from selected text.
- Adds a streaming inline AI prose edit popover across Writing, Lore, and Game.
- Adds a unified Command Palette (`⌘K` / `Ctrl+K`) with fuzzy scoring and MRU ordering across Writing, Lore, Game, and global workbench actions.
- Adds a side-by-side Writing Reference Pane for chapters, outlines, and Lore; adds chapter insertion, delete-with-auto-renumber, and manual renumbering (continuous or per-volume, with automatic backup), plus scoped TXT export by volume, chapter, or outline range.
- Unifies version snapshots, per-turn Agent checkpoints, and document/diff comments under one store with per-turn and per-file undo (replacing the separate redo button); pending `v0.8.0` review comments are backed up and migrated automatically on open. Also tracks prompt cache-write token usage and hardens stream recovery.
- Fixes native Gemini HTTP 400 errors on multi-turn tool-call replay, Antigravity CLI (`agy`) losing MCP host tools on resumed turns, Native Goal messaging and context inspection, duplicate replay and stale `provider-continuation` reuse in Native Game across Anthropic/OpenAI Responses/Gemini (with automatic backup and migration for `v0.8.0` story journals), and missing login-shell `PATH` in the macOS desktop backend.

## [v0.8.0] - 2026-11-18

### Brief / 简要说明

#### 中文

- 写作、通用对话和游戏可按会话选择 Grok Build 或 Antigravity CLI。外部模型列表加载更快，Codex App Server 兼容性也有改善。
- 聊天和游戏按会话或分支保存未发送的文字，刷新页面或切回后可以继续编辑。
- 导入角色卡时，可以逐项确认保留或覆盖同名资料。
- 修复游戏切换回合版本后重新生成时丢失早期状态和规划的问题，并改善外部引擎中断后的回合恢复。
- 改善 WebUI 自动更新的进程交接。局域网浏览时，需要在宿主机完成的管理操作会给出明确提示。

#### English

- Choose Grok Build or Antigravity CLI per conversation in Writing, General Chat, and Game. External model lists load faster, and Codex App Server compatibility has improved.
- Unsent text in chat and Game is saved per conversation or branch. Reload the page or return to the conversation to keep editing.
- When importing a character card, choose whether to keep or replace each Lore entry with the same name.
- Game retains earlier state and plans when you regenerate after switching turn versions. Interrupted turns also recover more reliably with external engines.
- WebUI update handoff is more reliable. When you browse over the LAN, Denova identifies management actions that require the host machine.

## [v0.7.3] - 2026-11-09

### Brief / 简要说明

#### 中文

- 修复 macOS、Windows 桌面版使用默认语言时，首次选择数据目录后崩溃、无法打开主窗口的问题。
- 修正 macOS 安装包的最低系统版本声明，与实际要求的 macOS 13 保持一致。

#### English

- Fixes macOS and Windows Desktop crashing before the main window opens after first selecting a data folder with the default language setting.
- Corrects the macOS package's minimum system version to match its existing macOS 13 requirement.

## [v0.7.2] - 2026-11-07

### Brief / 简要说明

#### 中文

- 主 Release 只保留五个 WebUI 包、两个桌面安装包与校验文件；桌面自动更新文件移至独立通道。
- v0.7.0、v0.7.1 桌面版需手动安装本版一次，之后继续自动更新；v0.7.1 WebUI 仍可自动升级。

#### English

- Limits the primary release to five WebUI archives, two desktop installers, and checksums. Desktop update files use a separate feed.
- Desktop v0.7.0 and v0.7.1 need one manual installation to switch feeds. WebUI v0.7.1 can still update automatically.

## [v0.7.1] - 2026-11-07

### Brief / 简要说明

#### 中文

- 下载入口明确区分 Desktop 桌面版与 WebUI 浏览器版，统一平台命名，移除多余的 macOS 桌面 ZIP。
- 保留 macOS Apple Silicon、Windows x64 桌面安装器和五种 WebUI 平台包，支持从 v0.7.0 升级。

#### English

- Separates Desktop and WebUI downloads, standardizes platform names, and removes the extra macOS desktop ZIP.
- Keeps macOS Apple Silicon and Windows x64 desktop installers and five WebUI builds, with upgrades from v0.7.0.

## [v0.7.0] - 2026-11-07

### Brief / 简要说明

#### 中文

- 首次提供 macOS Apple Silicon 与 Windows x64 桌面版，支持原生目录选择、后台任务和整包更新。
- Codex、Claude Code 接入原生工具与提问，写作和通用对话可复用浏览器／MCP 能力。
- 游戏控制台可就地调整本故事的叙事规则；叙事风格目录支持兼容导入 SillyTavern 预设。
- 章节结构支持章、卷—章、卷—章—节；已有作品可在书籍管理中预览调整并备份恢复。
- 新增图表统计，可按项目和日期查看稿量变化、章节进度、游戏活动与模型用量。
- 新增内置互动游戏创作 Skill，并支持按「游戏」分类管理 Skills。
- 更新前后可查看本次升级跨越的全部版本变化。

#### English

- Introduces macOS Apple Silicon and Windows x64 desktop apps with native folder selection, background tasks, and whole-application updates.
- Integrates native tools and questions from Codex and Claude Code, with browser/MCP support in Writing and General.
- Tune story-specific narrative rules in the Game console, and import SillyTavern presets from the narrative style directory.
- Choose chapters, volumes and chapters, or volumes, chapters and sections; preview and back up structure changes in Book Management.
- Adds chart-based statistics for manuscript changes, chapter progress, Game activity, and model usage by project and date.
- Adds a built-in interactive-game design Skill and a Game category for Skills.
- Shows changes across every version included in an upgrade, before and after installation.

### Added / 新增

- Codex 与 Claude Code 可直接使用原生读取、检索和 Shell 工具，原生提问与工具结果接入会话记录；写作和通用对话可复用已配置的原生浏览器／MCP 能力，受管正文编辑和游戏提交保留原有审阅与事务边界。
- Codex and Claude Code can use native read, research, and Shell tools, with questions and tool results preserved in conversation history. Writing and General can reuse configured native browser/MCP integrations while managed edits and Game submissions retain product review and transaction boundaries.

- 新增 MyGo 桌面分发，提供 macOS Apple Silicon DMG 与 Windows x64 EXE，复用 Web 的写作、游戏和数据目录，支持原生目录选择、后台任务和整包更新。
- Adds a MyGo desktop distribution for macOS Apple Silicon (DMG) and Windows x64 (EXE), sharing Web writing, Game and data folders, with native folder selection, background tasks and whole-application updates.

- 游戏控制台支持就地开关、编辑当前故事的叙事规则，可恢复预设或另存为共享风格。叙事风格目录兼容导入 SillyTavern 聊天补全预设：直接导入保留条目、顺序与默认启停，也可由 AI 整理；不执行宏或扩展脚本。
- The Game console can toggle and edit story-specific narrative rules, restore preset defaults, or save a reusable style. The narrative style directory imports SillyTavern Chat Completion presets with their text, order, and default activation states, or optional AI adaptation; macros and extension scripts are not executed.
- 新建和导入作品可选择一至三层章节结构，支持空卷、空章与分节编辑；已有作品可在书籍管理中预览转换，自动保存恢复版本，目录、Agent 阅读顺序与 TXT 导出保持一致。
- New and imported books support one to three manuscript levels, empty volumes and chapters, and section editing. Book Management previews conversions and saves recovery versions; navigation, Agent reading order and TXT exports share the hierarchy.
- 共通一级菜单新增「统计」，提供写作趋势、稿量分布、章节进度、游戏每日回合与故事线活动、模型调用与 Token 图表；稿量变化和模型用量从升级后开始记录，游戏活动从现存故事日志读取。可在常规设置中关闭本地统计，保留已有记录与创作内容。
- A shared Statistics destination adds writing trends, manuscript and chapter charts, daily Game turns and story activity, model calls, and token breakdowns. Manuscript changes and model usage are recorded after upgrading; Game activity comes from retained story journals. Local statistics can be disabled in General settings while keeping existing records and creative content.
- 新增内置互动游戏创作 Skill 与「游戏」分类，覆盖构思、世界与角色、成长体系、状态与规则、规划、开局及跑团诊断；增强网文与人物创作指导。
- Adds a built-in interactive-game design Skill and Game category, covering premises, worlds and characters, progression, state and rules, planning, openings, and play diagnostics, with stronger novel and character guidance.

### Changed / 变更

- 游戏预设可以只定义状态表模板，由 Agent 在开局选择模板并创建状态对象；主角可以使用任意适用的模板。
- Game presets can provide templates without initial state objects. The Agent chooses templates and creates those objects at the opening. The player character can use any applicable template.
- 软件更新展示当前版本到目标版本的变化，按版本阅读简要说明和详情；更新完成后保留本次升级范围，并提供完整历史入口。
- Software updates show changes from the current version to the target, with per-version summaries and details. Completed upgrades retain their comparison range and link to the full history.

### Fixed / 修复

- 修复作品文件结构变化后目录与统计未刷新，以及重新连接会话后实时执行过程无法展开的问题。
- Fixes stale navigation and statistics after project file structure changes, and live execution details that could not expand after reattaching to a conversation.

## [v0.6.3] - 2026-10-20

### Brief / 简要说明

#### 中文

- 新增可选决策模型、资料正文提及检索与内置网文创作 Skill。
- 修复原文修改后批注阻断发送，以及 Windows 文件定位误报失败的问题。

#### English

- Adds optional decision models, Lore text-mention search, and a built-in novel-writing Skill.
- Fixes comments blocking messages after source edits and false failures when revealing files on Windows.

### Added / 新增

- 可选决策模型支持游戏舞台素材选择、资料库语义分类和自动化语义触发，不确定或服务不可用时由语言模型兜底。
- Optional decision models handle Game stage media, Lore semantic classification, and automation semantic triggers, with language-model fallback for uncertain results or service failures.
- 资料详情新增「作品提及」：查找作品文件与指定故事分支的正文提及，定位文件或只读查看历史回合。
- Lore details now find text mentions in project files and a selected story branch, with file navigation and read-only historical narrative.
- 内置网文创作 Skill，支持构思、大纲、人物与规则设计、章节场景、长篇续航和改稿诊断。
- A built-in novel-writing Skill supports premises, outlines, characters and rules, scenes, long-form continuity, and revision.

### Fixed / 修复

- 修复编辑原文后批注阻断消息发送的问题；保留原文引用，并让 Agent 结合当前内容处理。
- Fixed document comments blocking messages after source edits; original quotes remain available for the Agent to reconcile with current content.
- 修复 Windows 文件定位已成功打开资源管理器却误报失败的问题。
- Fixed false failure reports after successfully revealing files in Windows Explorer.

## [v0.6.2] - 2026-10-19

### Brief / 简要说明

#### 中文

- 新增 DeepSeek、Perplexity 和 Tavily 搜索服务配置与测试，以及随回合、分支保存的游戏场景环境音。
- 修复游戏回合续写与恢复时的正文上下文丢失，以及局域网 HTTP 访问时的页面崩溃。

#### English

- Adds configurable DeepSeek, Perplexity, and Tavily search with connection testing, plus Game scene ambience saved with turns and branches.
- Fixes lost narrative context during Game turn continuation and recovery, and page crashes over LAN HTTP.

### Added / 新增

- 搜索支持 DeepSeek、Perplexity 和 Tavily，可在服务列表中管理密钥、选择默认服务并测试搜索；网页读取保持原有流程。
- Search supports DeepSeek, Perplexity, and Tavily with saved service credentials, a selectable default, and search testing; page reading keeps its existing flow.
- 游戏舞台支持选择资料库音频作为循环环境音，随回合与分支保存；可手动控制播放或允许 Agent 随场景切换。
- Game stages can loop Lore audio as scene ambience saved with turns and branches, with manual playback and optional Agent selection.

### Fixed / 修复

- 修复游戏回合补齐状态与选项时丢失已接受正文上下文的问题，并保持正常续轮与冷恢复的消息顺序。
- Fixed lost accepted narrative context while completing Game turn state and choices, preserving message order during continuation and cold recovery.
- 修复通过局域网 HTTP 地址访问时，浏览器缺少 `crypto.randomUUID` 导致页面崩溃及部分功能不可用的问题。
- Fixed page crashes and affected features when accessing Denova over LAN HTTP in browsers without `crypto.randomUUID`.

## [v0.6.1] - 2026-10-19

### Brief / 简要说明

#### 中文

- 修复从 v0.5.1 自动更新后页面无法重连，以及部分 Windows 环境无法自动打开浏览器的问题。
- 已遇到连接失败的用户，可保持 Denova 运行，按终端显示的地址重新打开页面后再更新。

#### English

- Fixes page reconnection after automatic updates from v0.5.1 and browser opening in affected Windows environments.
- If an old page is already disconnected, keep Denova running and reopen the address printed in its terminal before updating.

### Fixed / 修复

- 修复从 v0.5.1 自动更新时默认端口变化导致旧页面无法重连，以及 Windows 环境无法找到 `cmd` 时不能自动打开浏览器的问题。
- Fixed reconnection after automatic updates from v0.5.1 when the default port changes, and browser opening on Windows when `cmd` is unavailable through the environment.

## [v0.6.0] - 2026-10-18

### Brief / 简要说明

#### 中文

- 资料库支持自定义分类、文档式索引、关联引用与多媒体；游戏可用资料库背景和角色差分演出。
- 新增资源市场、统一导入导出，以及可扩展创作页面、工具和游戏的插件平台。
- 新增 Gemini 原生协议、会话正文搜索与导出、工作区快照，并改善长会话和大型项目性能。
- 自动更新支持后台检查、断点续传与安装恢复；升级会备份并迁移受影响的旧数据，不支持程序降级。

#### English

- Lore gains custom categories, document-style indexes, linked references and multimedia, with backgrounds and character sprites for Game stages.
- A resource marketplace and shared import/export support a plugin platform for creation pages, tools and custom games.
- Adds native Gemini support, conversation search and export, and workspace snapshots, with better performance for long sessions and large projects.
- Updates gain background checks, resumable downloads and installation recovery. Upgrades back up and migrate affected data; application downgrades are unsupported.

### Added / 新增

- 资料库支持分类卡片、自定义分类、文档式分组索引、@ 引用与反向引用；可向写作和游戏按组提供上下文，管理多图、音频与网络图片，并批量生成封面或带恢复点删除资料。
- Lore supports category cards, custom categories, grouped document indexes, @ references and backlinks, grouped context for Writing and Game, multiple images, audio and web images, and batch cover generation or deletion with recovery versions.

- 游戏舞台支持资料库背景、多角色差分和独立演出控制，演出随分支保存；新故事可选择已安装游戏，保留独立进度，并记住用户的开局偏好。
- Game stages support Lore backgrounds, multiple character sprites and presentation controls saved with each branch. New stories can use installed games, retain separate progress and remember opening preferences.

- 新增资源市场与统一导入导出，支持发现、预览和组合创作方案、Skills、资料、插件与游戏，管理来源、更新和备份，并逐项采纳资源包推荐的开局配置。
- Adds a resource marketplace and shared import/export for discovering, previewing and combining Creative Setups, Skills, Lore, plugins and games, with source tracking, updates, backups and optional package-recommended opening settings.

- 插件与游戏支持安装、配置、启停、开发、构建、独立预览和导出；插件可提供 Agent 工具、用户命令、独立面板和绑定 Project 的创作页面，支持图像编辑与多图参考等工作流。
- Plugins and games support installation, configuration, enablement, development, builds, isolated previews and export. Plugins can provide Agent tools, user commands, panels and Project-bound creation pages for workflows such as image editing and multiple image references.

- 新增 Gemini 原生协议，支持工具调用、图片输入和会话恢复；写作与通用对话支持正文搜索、Markdown 导出和 `/snapshot` 工作区版本命令。
- Adds native Gemini support with tool calls, image inputs and session recovery, plus conversation body search, Markdown export and the `/snapshot` workspace version command in Writing and General conversations.

- 更新支持后台检查、可选自动下载、活动任务结束后重启、断点续传和安装中断恢复；校验发布包并确认启动，失败保留诊断与程序备份。
- Updates support background checks, optional automatic downloads, restart after active tasks, resumable downloads and interrupted-installation recovery, with package verification, startup confirmation, diagnostics and program backups.

- 新增不包含创作内容的使用统计，首次告知确认后开始采集，默认开启，可在设置中随时关闭。
- Adds usage statistics without creative content, enabled by default after the first-use notice is acknowledged and configurable in Settings.

### Changed / 变更

- 改善启动、页面切换、编辑器恢复、大资料库、版本比较、自动化目录和长会话历史的加载性能，降低流式输出与大量工具结果的 CPU、内存和日志开销。
- Improves startup, navigation, editor restoration, large Lore libraries, version comparisons, Automation catalogs and long-session history, reducing CPU, memory and journal overhead for streaming and large tool results.

- 写作和通用对话使用 `/new` 新建独立会话，替代 `/clear`，保留原会话历史、目标与待办。
- Writing and General conversations use `/new` instead of `/clear` to start an independent session while preserving the original history, Goal and Todo.

- 升级会先备份再迁移受影响的旧资料分类、素材路径、Skill 安装来源与外部运行时控制记录。素材按场景归属保存，版本恢复保留历史可能引用的媒体；备份用于迁移失败恢复，不支持程序降级。
- Upgrades back up and migrate affected Lore categories, asset paths, Skill installation sources and external runtime control records. Assets are organized by use and ownership, and version restores retain media that history may reference. Backups support migration recovery; application downgrades are unsupported.

### Fixed / 修复

- 修复已发送图片预览消失、流式正文截断或回退、思考重复，以及 Safari 输入框删除失效的问题。
- Fixes disappearing sent-image previews, truncated or regressing streamed text, duplicated reasoning and broken deletion in the Safari composer.

- 修复 Agent 中断恢复后持续重连、压缩阻塞其他会话、误删恢复状态与旧排队指令无法管理的问题，保留已接受任务及命令重试结果。
- Fixes persistent reconnection after interrupted runs, compaction blocking other conversations, incorrectly cleared recovery state and stale queued controls, preserving accepted tasks and command retry results.

- 修复 Gemini 连续工具调用与恢复时签名丢失、Native 历史压缩后被严格聊天模板拒绝，以及新版 Claude 流式事件导致任务中断的问题。
- Fixes lost Gemini signatures across tool calls and recovery, strict chat templates rejecting compacted Native history, and newer Claude stream events interrupting tasks.

- 修复包含用户数据目录的代码项目添加失败、大型项目移除卡顿，以及远程 ZIP 和 Skill 下载未遵循代理设置的问题。
- Fixes failed registration of code projects containing a user data directory, stalls when removing large projects, and remote ZIP or Skill downloads bypassing proxy settings.

### Security / 安全

- 更新构建工具链与运行依赖，修复网络请求、文件访问和内容渲染相关的已知安全问题。
- Updates the build toolchain and runtime dependencies to fix known security issues in network requests, file access and content rendering.

## [v0.5.1] - 2026-09-28

### Brief / 简要说明

#### 中文

- 减少长会话在历史压缩、恢复和复用外部运行时会话时的开销。
- 修复 Native Agent 工具审批与暂停恢复，以及外部运行时取消排队写入后无法继续会话的问题。
- Skills 支持中文等多语言名称。

#### English

- Reduce long-conversation overhead during compaction, recovery, and external runtime session reuse.
- Fix Native Agent tool approvals and paused-task recovery, and unblock external runtime conversations after cancelling queued writes.
- Support multilingual Skill names, including Chinese.

### Added / 新增

- Skills 支持中文等多语言名称，可通过名称显式调用。
- Skills support multilingual names, including Chinese, with explicit invocation by name.

### Fixed / 修复

- Native Agent 在写作、通用对话与游戏中压缩历史后，只保留活动上下文，并在版本一致时直接恢复，减少长会话的历史读取与检查点开销；已有会话和旧检查点仍可读取、恢复。
- After compaction, Native Agent keeps an active context window for Writing, General, and Game and reuses aligned checkpoints, reducing long-session history reads and checkpoint work. Existing conversations and older checkpoints remain readable and recoverable.

- 修复 Native Agent 在本轮引用文件或项目指令修改后，工具审批失败或暂停任务无法继续的问题。新任务恢复时保留本轮已接受的上下文，下一轮读取最新内容。
- Fix Native Agent tool approvals and paused-task continuation after referenced files or project instructions change. New tasks retain accepted context on resume and read current content on the next turn.

- 写作与通用对话复用外部运行时会话时，跳过不必要的完整历史加载，减少长会话的准备开销。
- Skip unnecessary full-history loading when Writing and General conversations reuse an external runtime session, reducing preparation overhead for long conversations.

- 修复写作与通用对话使用外部运行时时，取消排队中的写入后无法继续会话或切换运行时的问题。
- Fix external-runtime Writing and General conversations remaining blocked after cancelling a queued write, preventing continuation or runtime switching.

## [v0.5.0] - 2026-09-22

### Brief / 简要说明

#### 中文

- 写作、通用对话与游戏支持 Native、Codex 和 Claude Code，可使用本机登录或兼容的 API 模型，并在回合间切换。
- 支持任务暂停与重启后恢复、读取本地图片，改善长任务与多图会话的压缩和断流重试。
- 新增游戏语音朗读、可搜索和更新的 Skills 技能库，以及安装包上传更新。
- 升级会自动备份受影响的会话记录；v0.4.5 无法直接读取新版记录，降级需恢复升级前备份并另行保留新增内容。

#### English

- Writing, General chat, and Game support Native, Codex, and Claude Code, with local sign-in or compatible API models and runtime switching between turns.
- Pause tasks and resume after restart, inspect local images, and use more reliable compaction and stream retries for long tasks and image-rich conversations.
- Added Game read-aloud, a searchable Skills library with updates, and updates from uploaded release archives.
- Affected conversation journals are backed up before upgrading. v0.4.5 cannot read the new records; downgrading requires restoring pre-upgrade backups and separately preserving newer content.

### Added / 新增

- 写作、通用对话、游戏及对应自定义 Agent 可在回合间切换 Native、Codex 和 Claude Code，使用本机登录或 Denova 中兼容的 API 模型。外部引擎保留持续会话和自身压缩；写作与通用对话支持 Goal，游戏不支持 Goal。
- Writing, General chat, Game, and their custom Agents can switch between Native, Codex, and Claude Code between turns using local sign-in or compatible API models in Denova. External engines retain their sessions and native compaction; Goals are supported in Writing and General chat, but not Game.

- 写作与游戏支持暂停整个 Agent 任务并在重启后继续，保留已接收输入、子任务和游戏已接纳草稿；可核实结果不明的中断操作或取消任务。
- Pause an entire Writing or Game Agent task and continue after restart, preserving accepted input, child tasks, and accepted Game drafts; verify uncertain interrupted operations or cancel the task.

- 游戏支持 OpenAI 兼容的语音朗读，可配置声线、自动朗读、引号与动作过滤，并控制暂停、语速和音量。
- Game supports OpenAI-compatible read-aloud with voice selection, automatic reading, quoted-text and action filters, pause, playback speed, and volume controls.

- Skills 新增可搜索的卡片式技能库和启用开关，可使用 `~/.agents/skills` 通用技能；远程安装支持默认关闭的每日自动更新，并保护本地修改、保留备份。
- Skills has a searchable card library with availability controls, optional shared Skills from `~/.agents/skills`, and opt-in daily updates for remote installs with local-edit protection and backups.

- Agent 可通过 `read` 查看本地图片与生成图；写作和游戏保留读取时的图片副本，重启后仍可分析。
- Agents can inspect local and generated images with `read`; Writing and Game retain captured image copies for analysis after restart.

- 支持在设置中上传 GitHub Release 安装包，离线校验后重启安装。
- Upload a GitHub Release archive in Settings, validate it offline, and restart to install.

### Fixed / 修复

- 改善写作与游戏的长任务、多图会话及重复压缩，避免误报容量不足和摘要来源不匹配；保留当前要求、近期工具结果与图片输入，超大工具输出可回读完整文件，重启后摘要仍可用。
- Improve compaction for long tasks, image-rich conversations, and repeated Game summaries, avoiding false capacity errors and source mismatches. Preserve current instructions, recent tool results, and image inputs; oversized tool output remains readable from files, and checkpoints survive restart.

- 修复生成中途断流无法重试的问题，重试等待可取消，且不会执行未接纳响应中的工具。
- Retry interrupted model streams with cancellable backoff and prevent tool execution from unaccepted responses.

- 修复设置部分保存失败后状态不同步、重试仍提交已撤回草稿的问题；保留未保存修改并展示逐文件结果。
- Fix stale settings state and retries submitting withdrawn drafts after partial saves; preserve unsaved edits and show per-file outcomes.

### Changed / 变更

- v0.4.5 无法读取新版任务恢复、压缩、外部运行时记录及 Agent Profile 配置。首次升级写入前为对应 journal 保留 `.pre-resilience-v1.bak`、`.pre-incremental-compaction-v2.bak` 或 `.pre-external-runtime-v1.bak`；旧游戏摘要会从原始历史重建。切回 Native 不会降级格式，降级需退出应用、恢复最早的升级前备份，并另行保留后续内容及配置。
- v0.4.5 cannot read the new task recovery, compaction, external runtime records, or Agent Profile settings. Before the first upgraded write, affected journals receive `.pre-resilience-v1.bak`, `.pre-incremental-compaction-v2.bak`, or `.pre-external-runtime-v1.bak`; old Game checkpoints are rebuilt from original history. Switching back to Native does not downgrade the format. To downgrade, stop the app, restore the earliest pre-upgrade backup, and separately preserve newer content and settings.

## [v0.4.5] - 2026-09-09

### Brief / 简要说明

#### 中文

- 修复写作与游戏的手动压缩和长故事反复压缩，摘要在继续回合与重启后保持有效。
- 修复版本对比显示旧快照中的运行时文件，以及 Windows 开发环境的请求连接延迟。
- 更新默认创作指令与内置叙事风格，迁移前备份旧默认内容，保留用户自定义内容。

#### English

- Fixed manual compaction in Writing and Game and repeated compaction in long stories; summaries remain valid across subsequent turns and restarts.
- Fixed version comparisons exposing runtime files from older snapshots and request connection delays in Windows development.
- Updated default creative instructions and built-in narrative styles, backing up retired defaults and preserving user customizations.

### Changed / 调整

- 清理默认创作指令中的破限提示，移除“直白情色”内置叙事风格；升级时备份并清理未修改的旧默认内容，保留用户自定义内容。
- Remove unrestricted-content instructions from the default creator template and retire the Direct Erotica preset; back up unchanged released defaults during migration and preserve user customizations.

### Fixed / 修复

- 修复写作和游戏在查看上下文分析或重启后无法手动压缩的问题，以及游戏继续回合后摘要失效、长故事反复压缩的问题。
- Fix manual context compaction after context analysis or restart in writing and games, and preserve game checkpoints across subsequent turns to prevent repeated compaction in long stories.

- 版本对比沿用当前文件排除规则，不再显示旧快照中的会话锁等运行时文件；改善 Windows 开发环境的 API 连接复用与本机双栈连接。
- Apply current file exclusions to historical version comparisons so runtime files such as session locks stay hidden; improve API connection reuse and local dual-stack connections in Windows development.

## [v0.4.4] - 2026-09-08

### Brief / 简要说明

#### 中文

- 首次开启局域网访问时自动生成随机用户名和密码，支持查看、复制与重新生成密码。
- 修复局域网地址误用代理虚拟网卡、开发环境端口不正确的问题。
- 修复长写作会话无法继续、子 Agent 结果读取失败，以及 Windows 版本管理报错。
- 修复同一轮对话中后续工具审批失败或卡片消失的问题，可连续审批并继续执行。
- 更新编辑器和 HTML 清理依赖，修复已知安全问题。

#### English

- Automatically generate a random username and password when enabling LAN access for the first time, with password viewing, copying, and regeneration.
- Fixed LAN links selecting proxy tunnel addresses or the wrong port in development.
- Fixed long writing conversations failing to continue, completed SubAgent result reads, and version management errors on Windows.
- Fixed subsequent tool approvals failing or disappearing within a run, allowing consecutive approvals and continued execution.
- Updated editor and HTML sanitization dependencies to address known security issues.

### Changed / 调整

- 首次开启局域网访问时自动补齐缺失的用户名和密码并一并保存，已有凭据继续保留；新密码可在当前设置页面查看、复制或重新生成。
- Enabling LAN access now generates and saves missing credentials together while preserving existing credentials; newly entered or generated passwords can be viewed, copied, or regenerated in the current settings page.

### Fixed / 修复

- 局域网链接优先使用有效的内网地址，跳过代理使用的测试网段，并在本机开发代理下沿用实际网页端口；地址提示与配对二维码保持一致。
- LAN links now prefer valid private network addresses, exclude proxy benchmarking networks, and preserve the actual web port behind a local development proxy; displayed addresses and pairing codes stay consistent.

- 修复 Windows 上活动会话的锁文件导致版本状态读取及快照创建失败的问题。
- Fixed active session lock files blocking version status and snapshot creation on Windows.

- 修复长写作会话因上下文索引错位而无法继续的问题，已有会话可在重新加载后正常续写。
- Fixed context index mismatches blocking long writing conversations; existing sessions can continue after reloading.

- 修复同一轮对话后续工具审批提交失败，以及待审批卡片被历史刷新覆盖的问题。
- Fixed subsequent tool approvals failing within a run and history refreshes hiding pending approval cards.

- 修复多个观察者同时读取子 Agent 完成结果时，会话句柄关闭导致的偶发失败。
- Fixed intermittent completed SubAgent result reads failing when another observer closes the shared session handle.

### Security / 安全

- 更新 Tiptap 与 DOMPurify，修复编辑器属性处理及 HTML 清理中的已知安全问题。
- Updated Tiptap and DOMPurify to fix known security issues in editor attribute handling and HTML sanitization.

## [v0.4.3] - 2026-09-07

### Brief / 简要说明

#### 中文

- 改善手机网页与 PWA 的写作、游戏、导航和输入体验。
- 修复局域网登录与刷新后的认证，支持一次性二维码登录。
- 修复 Agent 设置保存覆盖无关配置，并将异常对话历史的影响限制在对应会话内。

#### English

- Improved writing, gameplay, navigation, and input on mobile web and PWA.
- Fixed LAN sign-in and authentication after refresh, with one-use QR sign-in.
- Prevented Agent settings saves from overwriting unrelated profiles and isolated invalid conversation history to the affected session.


### Changed / 调整

- 优化手机网页与 PWA 的导航、写作和游戏交互：全屏工作面板、独立正文与 Agent 视图、剧情历史与分支列表，以及适应软键盘的输入布局；保留桌面布局。
- Improved mobile web and PWA navigation, writing, and gameplay with full-screen panels, separate editor and Agent views, readable story history and branches, and keyboard-aware input while preserving desktop layouts.

### Fixed / 修复

- 异常对话历史仅阻止对应会话或故事加载，避免影响其他会话和工作台使用。
- Invalid conversation history now blocks only the affected session or story, keeping other conversations and the workbench usable.

- 修复切换模型或保存 Agent 设置时覆盖无关配置文件的问题；按文件检查冲突并保留可恢复的变更记录。
- Fixed model selection and Agent settings saves overwriting unrelated profiles; each changed file now checks for conflicts and retains recoverable history.

- 修复局域网登录页面无法显示及刷新后反复认证的问题；浏览器可保持登录 30 天，并支持本机生成短时一次性登录二维码和链接。
- Fixed LAN sign-in pages failing to load and repeated authentication after refresh; browsers stay signed in for 30 days and can connect through short-lived, one-use QR codes and links created on the host.

## [v0.4.2] - 2026-09-06

### Brief / 简要说明

#### 中文

- 改善本地推理服务的内置工具调用兼容性，保留完整参数说明和执行校验。
- 记住手动选择的模型与思考强度，供后续同类对话和新故事使用。

#### English

- Improved built-in tool compatibility with local inference services while retaining full parameter guidance and execution validation.
- Remembered manually selected models and thinking levels for subsequent conversations of the same kind and new stories.

### Changed / 调整

- 手动调整模型或思考强度后，后续同类对话和新故事会沿用该选择，减少重复配置。
- Subsequent conversations of the same kind and new stories reuse manually selected models and thinking levels, reducing repeated setup.

### Fixed / 修复

- 简化内置工具的参数 Schema，改善本地推理服务的工具调用兼容性，同时保留参数校验和状态提交约束。
- Simplified built-in tool parameter schemas for local inference compatibility while preserving argument validation and state submission guarantees.

## [v0.4.1] - 2026-09-06

### Brief / 简要说明

#### 中文

- 修复工作台变更审阅页面崩溃、刷新后仍反复报错的问题。
- 明确 Agent 资料库写入规则：按人物、地点等独立实体或主题分条维护，更新时保留已有有效设定。

#### English

- Fixed workbench change-review crashes that could recur after refreshing.
- Clarified Agent lore-writing guidance to maintain separate entities or topics and preserve valid existing canon during updates.

### Fixed / 修复

- 修复正式构建中打开或恢复工作台变更审阅标签时出现 React 渲染异常、刷新后仍无法恢复的问题。
- Fixed a React rendering crash when opening or restoring workbench change-review tabs in production builds, including crashes that persisted after refreshing.

## [v0.4.0] - 2026-09-05

### Brief / 简要说明

#### 中文

v0.4.0 的核心是重建创作工作台与 Agent 执行底座：围绕 Project 统一创作资源，让持续对话、任务执行与恢复使用一致的会话机制。

- **统一 Project 工作台**：新增通用 Agent，书籍与本地目录都可作为项目；写作、游戏与共通工具采用并列导航，共享文件、资料库、终端和版本历史，支持多会话并行。
- **重建 Agent 运行与恢复**：统一保存对话、工具结果与任务状态，支持运行中追加指令、中断后继续及刷新或重启后恢复；新增自定义主 Agent、Goal 和脚本编排，统一管理 Skills、协作与权限。
- **重组游戏创作流程**：从组合预设改为故事自身配置，规划模板独立复用；单页完成开局，在故事控制台调整规划、事件与状态，并可从任意已保存回复创建分支。
- **统一模型接入**：语言与图像模型采用可复用的“连接 + 模型”配置，扩展 Responses、Anthropic、Gemini Image、Seedream 与 ComfyUI 等接入。
- **项目数据可整体迁移**：受管项目使用稳定身份和相对路径，退出应用后可将完整 `.denova` 目录跨 Windows、WSL、Linux 与 macOS 搬迁，保留会话、版本和附件。

**升级注意**：v0.3.3 数据按支持范围保留或先备份再迁移；旧全局 Automation 须在项目内重新创建，旧 Config Manager 历史不再展示，部分模型与上下文选项需重新设置。旧游戏预设中的自定义规划 Markdown 保留在备份中，不自动转换。

#### English

v0.4.0 rebuilds the creation workbench and Agent runtime around Projects, giving ongoing conversations, task execution, and recovery a consistent session model.

- **Unified Project workbench**: General Agents, Books, and local directories share project tools and parallel conversations; Writing, Game, and shared tools use peer navigation.
- **Rebuilt Agent runtime**: Conversations, tool results, and task state persist together, with follow-ups, resumable interruptions, restart recovery, custom main Agents, Goals, and scripting.
- **Restructured Game creation**: Stories own their settings; reusable Planning Templates, single-page setup, the Story Console, and branching from any saved reply reshape the workflow.
- **Unified model setup**: Reusable connections and model profiles expand language and image-provider support.
- **Portable project data**: Managed Projects retain history, versions, and attachments when moving the complete `.denova` directory across supported systems after shutdown.

**Upgrade note**: Supported v0.3.3 data is retained or migrated after backup. Recreate global Automations within Projects; old Config Manager history is no longer displayed, and some model/context options need reselection. Custom planning Markdown from old Game Presets remains in backups and is not converted automatically.

### Major changes / 重大变更

#### 中文

- **以 Project 统一创作工作台与资源。** 从写作、游戏模式切换改为并列一级导航；新增通用 Agent，书籍和任意本地目录可运行多个通用或写作会话。Files、资料库、阅读器、终端与版本历史在工作台内共享，配置对话与 Automation 也归入 Project 会话。双栏布局可持久保存，文件按类型使用文档、源码或图片视图，并共享自动保存、冲突保护与版本恢复。
- **以持久会话重建 Agent 执行。** 写作、通用对话、图像、自动化与游戏复用统一运行机制；每个逻辑会话以一份日志保存对话、工具结果、Goal、待办和上下文压缩等恢复状态，减少刷新、重连和重启后的丢失或重复。运行中可追加 Follow Up，中断后可继续；会话独立保存模型与权限。新增自定义主 Agent、Goal、JavaScript `script` 编排和 Project `AGENTS.md`，既有 Skills 与 SubAgent 协作纳入统一配置和执行机制，支持 Ask、Write、Full access 权限模式。主 Agent 默认自行处理任务，仅在用户或 Skill 明确要求时委派。Agent 配置本身也作为受管 Project 管理，可通过会话、Files 与版本历史维护。
- **将游戏规划与故事配置分开。** v0.3.3 由组合预设提供的叙事、事件、检定、状态与图像选择，现在直接保存在故事上；规划独立为五种内置方式及可自定义的规划模板。创建故事采用单页开局，故事控制台集中管理规划、事件与状态，并支持从任意已保存 AI 回复创建和管理分支。创作者可以分别调整故事的运行配置与后续剧情规划。
- **将模型服务连接与模型选项分开。** 同一连接可复用到多个模型，支持语言模型发现、批量添加和连接测试；协议覆盖 OpenAI Chat Completions、Responses、Anthropic Messages 及自定义兼容端点。图像接入扩展为 OpenAI Images、xAI/Grok、火山方舟 Seedream、Google Gemini Image 与 ComfyUI Workflow，多图任务保留部分成功结果。思考强度与单模型输出上限统一配置，改善长会话、工具调用和不同服务商之间的兼容性。
- **让项目数据脱离本机绝对路径。** 受管 Project 使用稳定 Project ID，数据目录内引用改为规范相对路径；退出 Denova 后，完整 `.denova` 目录可跨 Windows、WSL、Linux 与 macOS 移动或复制，会话、游戏、版本、附件、工具产物和自动化随项目保留。v0.3.3 数据按支持范围先备份再迁移；外部 Project 的内容不包含在数据目录内，不承诺随目录跨系统迁移。

#### English

- **One Project workbench for creation and resources.** Peer top-level navigation replaces Writing/Game mode switching. General Agents are added, and Books or arbitrary local directories can run multiple General or Writing conversations. Files, Lore, Reader, terminals, and version history share the workbench; configuration conversations and Automations also belong to Project sessions. Persistent split layouts and file-appropriate document, source, or image views share autosave, conflict protection, and version restoration.
- **An Agent runtime built around durable sessions.** Writing, General chat, Image, Automation, and Game share execution mechanisms. Each logical session keeps conversations, tool results, Goals, todos, and context-compaction state in one journal, reducing loss or duplication after refresh, reconnect, or restart. Runs accept follow-ups and support resumable interruptions; sessions retain their own model and permissions. Custom main Agents, Goals, JavaScript scripting, and Project instructions extend the existing Skills and SubAgent capabilities under shared configuration and execution, with Ask, Write, and Full access modes. Delegation remains opt-in through user or Skill instructions. Agent configuration is itself managed as a Project with conversations, Files, and version history.
- **Game planning separated from story settings.** Narrative, event, check, state, and image selections previously supplied by composition presets now belong directly to each story. Planning becomes independently reusable through five built-in approaches and custom Planning Templates. Single-page setup, a consolidated Story Console, and branching from any saved AI reply let creators adjust story settings and future plot plans separately.
- **Model connections separated from model options.** Multiple models reuse one connection, with language-model discovery, batch addition, and connection tests. Protocols include OpenAI Chat Completions, Responses, Anthropic Messages, and custom-compatible endpoints. Image support covers OpenAI Images, xAI/Grok, Volcengine Ark Seedream, Google Gemini Image, and ComfyUI Workflow, preserving partial success in multi-image jobs. Unified thinking settings and per-model output caps improve long-session, tool-call, and provider compatibility.
- **Project data independent of host paths.** Managed Projects use stable IDs and normalized relative references. After Denova exits, the complete `.denova` directory can move or be copied across Windows, WSL, Linux, and macOS with sessions, Game state, versions, attachments, tool artifacts, and Automations intact. Supported v0.3.3 data migrates after backup. External Project contents are outside the data directory and are not covered by this cross-system portability guarantee.

### Incompatible data changes / 用户数据不兼容变更

- v0.3.3 的游戏预设不再作为运行时组合配置。故事首次打开时会先备份原故事日志和引用的旧预设，再保留当时实际生效的叙事、事件、检定、状态、图像及规则展示配置，并切换到默认规划模板；旧预设中的自定义规划 Markdown 不自动转换，原内容保留在迁移备份中。
- v0.3.3 Game Presets no longer act as runtime composition settings. When a story is first opened, Denova backs up its journal and referenced legacy preset, preserves the effective narrative, event, check, state, image, and rule-visibility selections on the story, and selects the default Planning Template. Custom planning Markdown is not converted automatically and remains available in the migration backup.
- v0.3.3 的独立 Config Manager 会话、专属设置和用户级全局 Automation 任务文件会保留，但不再展示、触发或参与运行；后续配置对话使用对应 Project 的统一会话列表，需要继续使用的 Automation 须在对应 Project 下重新创建。
- Standalone v0.3.3 Config Manager sessions, dedicated settings, and user-level global Automation files are retained but no longer displayed, triggered, or used at runtime. Future configuration conversations use the Project's shared conversation list, and Automations that remain needed must be recreated in that Project.
- v0.3.3 的旧思考、输出上限、工具结果保留、低层 Cleanup 与 `labs.continual_learning` 设置不再生效；升级后需重新选择当前选项。有效用户级 Agent 设置会在备份后迁入 `.denova/agents` Profile，Project 覆盖继续保留。
- Legacy v0.3.3 thinking, output-limit, tool-result retention, low-level Cleanup, and `labs.continual_learning` settings no longer take effect and must be reselected where applicable. Active user-level Agent settings are backed up before migration into `.denova/agents` Profiles, while Project overrides remain intact.

### Major fixes / 重要修复

- 修复 Agent 流式输出和子 Agent 写作时界面明显卡顿的问题。
- Fixed severe UI stalls during Agent streaming and delegated writing.
- 修复子 Agent 成功写入文件后被错误标记为失败、导致主 Agent 重复写入的问题。
- Fixed delegated Agents reporting failure after successful file writes, which could cause the parent Agent to repeat the writes.

- Agent 首轮上下文现在直接包含当前可用的 Skill 目录，按名称加载只需一次工具调用；显式 `/<skill-name>` 仍会直接预载，减少等待和无效上下文消耗。
- The first Agent context now includes the available Skill catalog, so loading by name takes one tool call; explicit `/<skill-name>` invocations remain preloaded, reducing latency and unnecessary context usage.

- 修复首次切换 v0.3.3 书籍时工作区路径与 Project ID 短暂不同步而报错的问题；切换现在会一次发布完整 Project 身份，无需刷新恢复。
- Fixed first-switch errors for v0.3.3 Books caused by the workspace path and Project ID updating separately; switches now publish one complete Project identity without requiring a refresh.
- 修复数据目录绝对路径参与 Project 与会话身份，以及部分 v0.3.3 游戏故事含旧上下文事件的问题；搬迁或升级后不再出现历史消失、重复 Project 或故事无法打开，迁移会先备份原始数据再原子更新。
- Fixed absolute data-directory paths participating in Project and session identity, along with obsolete context events in some v0.3.3 Game stories. Relocation or upgrade no longer causes missing history, duplicate Projects, or stories that fail to open, and migrations back up source data before atomic updates.
- 修复跨轮、工具调用、刷新、重连、中断、继续或重启后推理上下文、消息、工具结果和已提交内容丢失或重复的问题；主动中断现在进入可恢复暂停，Token 校准不会再下调保守上下文估算。
- Fixed reasoning context, messages, tool results, or committed content being lost or duplicated across turns, tool calls, refresh, reconnect, interruption, continuation, or restart. User interruption now creates a resumable pause, and token calibration no longer lowers conservative context estimates.
- 修复写作与资料编辑中的自动保存、外部修改合并、评论消费和版本恢复问题，避免草稿被覆盖或已提交反馈重复出现。
- Fixed autosave, external-edit merging, comment consumption, and version restoration in Writing and Lore, preventing draft overwrites and submitted feedback from reappearing.
- 修复游戏检定重复应用故事修正、重生成重试丢失原回合、生成中调校丢弃正文，以及空回合崩溃、历史跳转和刷新后重复回放等问题；规则模板修正由后端解析，大成功与大失败仅由自然 20/1 触发。
- Fixed Game checks applying story tuning twice, regeneration retries losing their target, tuning during generation discarding prose, empty-turn crashes, incorrect history navigation, and settled content replaying after refresh. Rule-template modifiers are resolved by the backend, and critical success or failure requires a natural 20 or 1.
- 修复内置终端退出、重连、主题和 PTY 生命周期问题，交互式 CLI 退出后可可靠返回原工作目录的 Shell。
- Fixed embedded-terminal exit, reconnect, theme, and PTY lifecycle issues so interactive tools reliably return to the shell in the original working directory.
- 修复 DeepSeek、MiniMax、Claude 等模型及游戏回合输出上限过低，以及 DeepSeek 思考模式在工具结果投影或启动 SubAgent 后未回传 `reasoning_content` 而失败的问题。
- Fixed incorrectly low output limits for DeepSeek, MiniMax, Claude, and Game turns, plus DeepSeek thinking-mode failures when `reasoning_content` was not replayed after tool-result projection or SubAgent startup.
- 模型回复达到输出或上下文限制、被内容过滤或被服务商标记未完成时，会保留已生成内容、按真实原因提示并阻止执行可能残缺的工具参数；模型最大输出 Token 现在同时参与上下文预算，压缩摘要使用独立的有界输出。
- Model responses that reach output or context limits, are content-filtered, or are marked incomplete now retain generated content, report the actual reason, and block potentially partial tool arguments. Model output caps now also participate in context budgeting, while checkpoint summaries use their own bounded output.
- 应用内更新在 Release 缺少 `checksums.txt` 时会拒绝安装，不再跳过完整性校验。
- In-app updates now refuse releases without `checksums.txt` instead of skipping integrity verification.
- 升级 Go、`go-git` 与 `x/image` 安全基线，修复标准库、Git 路径/符号链接和 WebP 解码相关漏洞。
- Upgraded Go, `go-git`, and `x/image` security baselines to address standard-library, Git path/symlink, and WebP decoding vulnerabilities.

## [v0.3.3] - 2026-07-25

- 修复写作编辑器与对话框切换时输入法被重置的问题。
- Fixed IME resets when switching between the Writing editor and chat.
- 每个 Markdown 文件使用独立撤销历史，跨标签页撤销不再串改内容。
- Each Markdown file now has an isolated undo history, preventing cross-tab edits during undo.

## [v0.3.2] - 2026-07-23

- Agent 对话按 Run 聚合为可折叠的执行过程；工作台支持跨 Project、多会话真正并行运行。
- Agent conversations are grouped into collapsible run histories, while Workspace supports true concurrent conversations across Projects.
- Skills 新增分类与能力声明，工具参数支持安全规范化，网页搜索支持可替换 Provider 与抓取回退。
- Skills gained categories and capability declarations, tool arguments gained safe normalization, and web access gained replaceable search providers and fetch fallbacks.
- 编辑器自动保存和 Git 自动版本改为修改后延迟执行，并用 revision/CAS 与三方合并保护并发编辑。
- Editor autosave and Git versions now run after edit idle periods, with revision/CAS checks and three-way merging for concurrent changes.
- 游戏历史、模型上下文和 UI 展示拆分为独立投影，并强化最新回合编辑、重生成与恢复的一致性。
- Game history, model context, and UI rendering now use separate projections with safer latest-turn editing, regeneration, and recovery.

## [v0.3.1] - 2026-07-23

- Agent Trace 支持复制 Run ID 和导出完整 JSONL；前端独立启动可显式指定后端端口。
- Agent Trace can copy Run IDs and export complete JSONL traces; standalone frontend startup can target an explicit backend port.
- 修复端口冲突、Windows 设置自动保存和游戏正文候选重复等关键问题。
- Fixed important port-conflict, Windows settings-autosave, and duplicate Game narrative issues.

## [v0.3.0] - 2026-07-22

- 写作模式新增持久化 Change Review、正文评论、跨重启 Undo/Redo、正则替换和带备份的全局替换。
- Writing added durable Change Review, document comments, restart-safe undo/redo, regex replacement, and backed-up workspace-wide replacement.
- 游戏模式新增导演运行策略、故事级状态结构、Actor 归档/恢复、状态布局、回复修正和全屏导演台。
- Game added Director policies, story-scoped state schemas, Actor archive/restore, state layouts, response correction, and a full-screen Director Desk.
- 自动保存、三方合并、工作区变更账本、崩溃恢复与活动任务重连统一为更可靠的数据保护链路。
- Unified autosave, three-way merging, workspace change journals, crash recovery, and active-task reconnection into a safer data pipeline.
- 新增上下文检查、完整 Trace、更平滑的流式展示和 Unicode 规范化安全升级。
- Added context inspection, complete traces, smoother streaming, and a Unicode normalization security update.

## [v0.2.0] - 2026-07-15

- 写作工作台与 AI 互动叙事统一到长期创作架构，明确 Story Director、Actor State、事件、TRPG、资料与历史边界。
- Unified the Writing workbench and interactive narrative around clear Story Director, Actor State, event, TRPG, Lore, and history boundaries.
- Agent/Subagent 新增可配置 Skills、上下文压缩、工具结果策略、运行计划、自动化和本地 Trace。
- Agent and Subagent workflows gained configurable Skills, context compaction, tool-result policies, plans, automation, and local traces.
- 游戏当前状态改为摘要优先的自适应布局，并支持安全恢复无效的旧预设覆盖。
- Game Current State moved to an adaptive summary-first layout with safe recovery for invalid legacy preset overrides.
- 资料库新增按需加载、批量读取、revision 保护和 Tavern 角色卡/世界书导入。
- Lore gained on-demand loading, batch reads, revision protection, and Tavern character-card/world-book imports.

## [v0.1.18] - 2026-07-01

- 完成 Denova 品牌与分发命名切换，Release 包只提供 `denova` / `denova.exe`。
- Completed the Denova branding and distribution rename; release packages now use only `denova` / `denova.exe`.
- 新增新用户引导、消息中心、PWA/移动端主屏和前端内嵌自托管能力。
- Added onboarding, a message center, PWA/mobile home-screen support, and embedded-web self-hosting.
- 完善移动端写作与游戏的输入、弹窗、文件操作、故事记忆与分支导航。
- Expanded mobile Writing and Game input, dialogs, file actions, story memory, and branch navigation.
- 改进书籍封面、互动图像、Plan Mode 和资源保存冲突保护。
- Improved book covers, interactive images, Plan Mode, and resource-save conflict protection.

## [v0.1.17] - 2026-06-27

- 新增章节插图与互动图像生成工作流，并完善模型设置和故事开局交互。
- Added chapter-illustration and interactive-image workflows, with improved model settings and story-opening controls.

## [v0.1.16] - 2026-06-27

- 新增图像生成配置和默认模型别名支持。
- Added image-generation settings and default model aliases.

## [v0.1.15] - 2026-06-27

- 完善 Writing Agent 配置、运行控制和应用内更新体验。
- Improved Writing Agent configuration, run controls, and in-app updates.

## [v0.1.14] - 2026-06-26

- 新增写作 Skill 预设、配置工具和 Subagent 会话详情，并强化 Agent 启动与更新稳定性。
- Added Writing Skill presets, configuration tools, and Subagent session details, while improving Agent startup and updater reliability.

## [v0.1.13] - 2026-06-24

- 改进 Agent 上下文缓存、配置资源管理和移动端适配，并隔离配置管理会话。
- Improved Agent context caching, configuration resources, mobile layouts, and Config Manager session isolation.

## [v0.1.12] - 2026-06-20

- 重构互动故事记忆与状态 Schema，并补充上下文控制和失败重试。
- Reworked interactive-story memory and state schemas with stronger context controls and retry behavior.

## [v0.1.11] - 2026-06-18

- 新增故事开局、资料启用状态、Tavern 卡导入与记忆召回。
- Added story openings, Lore enablement, Tavern-card import, and memory recall.
- 新增自动化触发、消息收件箱、GitHub Release 更新器和深浅主题。
- Added automation triggers, an inbox, a GitHub Release updater, and light/dark themes.

## [v0.1.10] - 2026-06-12

- 改进工作区删除与恢复安全性。
- Improved workspace deletion and recovery safety.

## [v0.1.9] - 2026-06-12

- 修复空工作区启动、Skills 与互动叙事回归，完成核心架构稳定性清理。
- Fixed empty-workspace startup, Skills, and interactive-story regressions, with core architecture stabilization.

## [v0.1.8] - 2026-06-11

- 新增网页搜索和自定义 Skills。
- Added web search and custom Skills.

## [v0.1.7] - 2026-06-10

- 新增现有小说导入、自动化、工作区版本历史、中英文本地化和全局字号设置。
- Added existing-novel import, automation, workspace version history, Chinese/English localization, and global font sizing.

## [v0.1.6] - 2026-06-05

- 新增角色状态跟踪，增强资料管理，并将版本能力收敛为本地快照。
- Added character-state tracking, improved Lore management, and consolidated versioning around local snapshots.

## [v0.1.5] - 2026-06-02

- 资料库迁移为结构化数据并支持渐进加载与批量操作；资料、导演和写作工作区升级为完整 IDE 页面。
- Migrated Lore to structured storage with progressive loading and batch operations, and promoted Lore, Director, and Writing surfaces to full IDE pages.
- 互动故事新增回合版本切换、行动候选和按 Agent 配置的模型 Profile。
- Interactive stories gained turn versioning, action choices, and per-Agent model Profiles.

## [v0.1.4] - 2026-05-29

- 建立可玩的互动故事工作台，支持流式回合、状态、分支路线、行动候选和可中断生成。
- Introduced the playable interactive-story workbench with streaming turns, state, branch routes, action choices, and interruptible generation.
- 资料库升级为结构化 Lore Item，并新增资料 Agent、导演配置和 Tavern v2 角色卡导入。
- Upgraded Lore to structured items and added a Lore Agent, Director configuration, and Tavern v2 character-card import.
- 写作工作台新增作品统计，并统一写作与游戏的紧凑导航、字体和布局设置。
- Added manuscript statistics and unified compact navigation, typography, and layout controls across Writing and Game.

## [v0.1.3] - 2026-05-24

- 工作区新增多 Tab、分层设置、无工作区引导和 `brainstorm.md` 创作流程。
- Added multi-tab workspaces, layered settings, empty-workspace onboarding, and the `brainstorm.md` creation flow.
- Agent 新增异常中断恢复、上下文边界和场景化风格规则。
- Added Agent interruption recovery, context boundaries, and scene-specific style rules.

## [v0.1.2] - 2026-05-18

- 新增多会话管理、`/clear` 上下文分界、可调工作区布局和章节版本 Diff/回滚界面。
- Added multi-session management, `/clear` context boundaries, resizable workspace layouts, and chapter version diff/rollback views.

## [v0.1.1] - 2026-05-17

- 发布基于 React、TipTap 与 Go/Hertz 的首个 Web 小说 IDE，包含文件树、Markdown 编辑、自动保存和三栏工作区。
- Released the first web novel IDE based on React, TipTap, and Go/Hertz, with a file tree, Markdown editing, autosave, and a three-pane workspace.
- 创作 Agent 支持 SSE 流式输出、思考与工具时间线、中断、风格引用和 `CREATOR.md` 指令。
- The Writing Agent supports SSE streaming, reasoning/tool timelines, interruption, style references, and `CREATOR.md` instructions.
- 新增本地版本管理、书籍切换和基础会话持久化，并移除旧 TUI。
- Added local version management, book switching, and basic session persistence, and removed the former TUI.
