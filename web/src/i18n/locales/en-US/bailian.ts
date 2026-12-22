const bailian = {
  'bailian.error.unconfigured': 'Configure the Aliyun Bailian service URL, API key, model and voice first.',
  'bailian.error.url': 'Enter a valid Aliyun Bailian service URL.',
  'bailian.error.auth': 'Aliyun Bailian authentication failed. Check the API key.',
  'bailian.error.model': 'Aliyun Bailian rejected the model or request parameters. Check the model ID and configuration.',
  'bailian.error.rateLimit': 'Aliyun Bailian rate limit or quota was reached. Retry later.',
  'bailian.error.service': 'The Aliyun Bailian service is temporarily unavailable. Retry later.',
  'bailian.error.network': 'Could not reach the Aliyun Bailian service. Check the network connection.',
  'bailian.error.timeout': 'The Aliyun Bailian request timed out. Retry later.',
  'bailian.error.canceled': 'The Aliyun Bailian request was canceled.',
  'bailian.error.missingResult': 'Aliyun Bailian did not return a usable result.',
  'bailian.error.resultExpired': 'The Aliyun Bailian result link expired.',
  'bailian.error.download': 'Could not download the Aliyun Bailian result.',
  'bailian.error.media': 'Aliyun Bailian returned content that is not a valid media file.',
} as const

export default bailian
