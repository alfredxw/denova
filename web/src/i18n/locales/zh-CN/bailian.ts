const bailian = {
  'bailian.error.unconfigured': '请先填写阿里云百炼的服务地址、API 密钥、模型和声线。',
  'bailian.error.url': '请输入有效的阿里云百炼服务地址。',
  'bailian.error.auth': '阿里云百炼鉴权失败，请检查 API 密钥。',
  'bailian.error.model': '阿里云百炼拒绝了模型或请求参数，请检查模型 ID 与配置。',
  'bailian.error.rateLimit': '阿里云百炼限流或额度不足，请稍后重试。',
  'bailian.error.service': '阿里云百炼服务暂时不可用，请稍后重试。',
  'bailian.error.network': '无法连接阿里云百炼服务，请检查网络。',
  'bailian.error.timeout': '阿里云百炼请求超时，请稍后重试。',
  'bailian.error.canceled': '阿里云百炼请求已取消。',
  'bailian.error.missingResult': '阿里云百炼没有返回可用的结果。',
  'bailian.error.resultExpired': '阿里云百炼返回的结果链接已过期。',
  'bailian.error.download': '下载阿里云百炼返回的结果失败。',
  'bailian.error.media': '阿里云百炼返回的内容不是有效的媒体文件。',
} as const

export default bailian
