//go:build !gemini && !mistral

package llm

// Build error guard: starcurate requires exactly one provider build tag (-tags gemini or -tags mistral).
func NewBatchProvider(_ ProviderConfig) (BatchProvider, error) {
	return nil, errMissingBuildTag
}

var errMissingBuildTag = compileError_BuildWithTagsGeminiOrMistral
