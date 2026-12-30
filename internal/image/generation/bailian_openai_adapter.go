package generation

import "net/http"

// BailianOpenAIAdapter keeps saved profiles that use the legacy
// bailian-openai-images protocol ID working. Token Plan does not expose a
// working OpenAI-compatible Images route, so both Bailian image protocols use
// the native DashScope multimodal adapter.
type BailianOpenAIAdapter = BailianMultimodalAdapter

func NewBailianOpenAIAdapter(httpClient *http.Client) *BailianOpenAIAdapter {
	return NewBailianMultimodalAdapter(httpClient)
}
