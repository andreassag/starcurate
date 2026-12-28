//go:build gemini && mistral

package llm

// Build error guard: do not compile both gemini and mistral providers into the same binary.
func NewBatchProvider(_ ProviderConfig) (BatchProvider, error) {
	return nil, errConflictingBuildTags
}

var errConflictingBuildTags = compileError_SpecifyOnlyOneOfGeminiOrMistral
