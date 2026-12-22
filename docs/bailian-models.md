# 阿里云百炼模型接入

Denova 支持通过阿里云百炼 Token Plan 使用文生图、语音合成和决策模型。三类能力共用同一套 Base URL 与 API Key，但使用各自的原生协议；配置均在设置页完成，API Key 只保存在后端配置中，不会进入前端响应、日志或模型上下文。

## 支持范围

| 能力 | 模型 | 协议 | 设置位置 |
| --- | --- | --- | --- |
| 文生图 | `qwen-image-3.0-pro` | `bailian-multimodal-images`（DashScope 多模态同步） | 设置 → 图像生成 |
| 文生图 | `wan2.7-image-pro` | `bailian-multimodal-images`（DashScope 多模态同步） | 设置 → 图像生成 |
| 语音合成 | `qwen-audio-3.0-tts-plus` | DashScope 语音合成 | 设置 → 语音朗读 |
| 决策模型 | `decision-model` | System One | 设置 → 决策模型 |

Token Plan 的 Base URL 为 `https://token-plan.cn-beijing.maas.aliyuncs.com`。也可以填写带 `/compatible-mode/v1` 后缀的兼容地址，Denova 会统一推导出原点和各协议路径。API Key 使用 Token Plan 的 `sk-sp-` 密钥。

首期不提供音色克隆、流式语音或图像遮罩编辑。

## 模型自动发现

在「图像生成」「语音朗读」和「决策模型」中，填写百炼 Token Plan 的 Base URL（决策模型为 System One 地址）和 API Key 后，模型名称字段会自动请求 `{原点}/compatible-mode/v1/models` 获取候选模型，也可以点击刷新按钮重新获取。候选会按能力筛选：图像模型只显示包含 `image` 且不含 `video` 的 ID，语音模型只显示包含 `tts` 的 ID，决策模型只显示包含 `decision` 的 ID。模型名称始终可以手动输入，自动发现只提供建议；其他服务商仍使用普通输入框。

## 图像生成

在「图像生成」中新建端点，服务类型选择「阿里云百炼」。默认协议为 `bailian-multimodal-images`，`qwen-image-3.0-pro` 与 `wan2.7-image-pro` 都使用同一个 DashScope 原生多模态同步接口：Denova 请求 `{原点}/api/v1/services/aigc/multimodal-generation/generation`，在 `input.messages[].content` 中提交文字和最多 3 张参考图，支持 `model`、`n`（1–6）、`size`、`prompt_extend`、`negative_prompt`、`thinking_mode`、`watermark`、`seed` 和 `enable_sequential`。界面可继续填写 `WxH` 形式的尺寸，请求时会转换为原生接口要求的 `W*H`。

旧配置中的 `bailian-openai-images` 协议 ID 仍然保留，并自动改用上述原生多模态接口，无需重新编辑已有配置。Token Plan 不提供可用的 OpenAI 兼容 Images 路由，因此 Denova 不再请求 `/compatible-mode/v1/images/generations`。

图像模型最多一次返回 6 张；单张失败不会丢失其他成功结果。图像协议不支持遮罩参数。连接测试会发起一次最小真实生成请求（未指定尺寸时使用 `1024*1024`），但不保存返回的图片。

## 语音合成

在「语音朗读」中把服务类型切换为「阿里云百炼」，填写 Base URL、API Key、模型和声线。示例：

- Base URL：`https://token-plan.cn-beijing.maas.aliyuncs.com`
- 模型：`qwen-audio-3.0-tts-plus`
- 声线：`longanhuan_v3.6`（可在设置页替换为账号可用的声线）

Denova 请求 `{原点}/api/v1/services/audio/tts/SpeechSynthesizer`，把 `text`、`voice`、`format`、`sample_rate`、`rate`、`volume`、`pitch` 和 `instruction` 放在 `input` 中。首期只接受 MP3 输出，单次合成文本上限为 4096 个字符，音频上限 32 MB。``provider = "openai"`` 或不填服务类型时，继续使用原有的 OpenAI 兼容语音接口。

## 决策模型

在「决策模型」中点击「阿里云百炼模板」，会创建指向 `{原点}/compatible-mode/v1/systemone` 的端点和默认模型 `decision-model`。接口支持三种题型：

- `choice`：给出若干选项，返回 `choice`。
- `noul`：返回 `noul`（0–1 的概率）。
- `score`：给出 2–10 个有序等级，返回 `score`、`legend` 和 `probabilities`。

已有的选择和阈值行为保持不变。每个决策模型配置下方提供「测试连接」按钮，会通过同一套 `decision.Evaluate` 路径发送一个最小的 `choice` 问题；成功时显示耗时和模型名称，失败时只返回不包含 API Key 或上游原始响应内容的安全诊断。

## 错误与排查

百炼错误使用稳定的错误键，便于界面本地化和排查：

| 错误键 | 含义 |
| --- | --- |
| `bailian.error.unconfigured` | 缺少 Base URL、API Key、模型或声线 |
| `bailian.error.url` | Base URL 不合法 |
| `bailian.error.auth` | 鉴权失败（401/403） |
| `bailian.error.model` | 模型、参数或请求格式被拒绝（400/404/422） |
| `bailian.error.rateLimit` | 限流或额度不足（429） |
| `bailian.error.service` | 上游服务异常或未知错误 |
| `bailian.error.network` / `bailian.error.timeout` | 网络或超时 |
| `bailian.error.missingResult` / `bailian.error.resultExpired` | 没有返回结果，或结果链接已过期 |
| `bailian.error.download` / `bailian.error.media` | 结果下载失败，或返回的不是有效媒体 |

常见检查项：确认使用的是 Token Plan 的 Base URL 和 `sk-sp-` 密钥；确认模型 ID 与协议匹配；确认模型已在百炼控制台开通；检查网络是否允许访问 `token-plan.cn-beijing.maas.aliyuncs.com`。语音输入超过 4096 个字符时需要先缩短文本或分段。
