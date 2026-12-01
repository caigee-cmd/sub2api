package service

import "github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"

// UsesGeminiUpstream 报告这个 OpenAI API Key 账号的上游是 Gemini generateContent。
// 平台仍是 openai，所以账号继续留在 OpenAI 分组里被调度。
func (a *Account) UsesGeminiUpstream() bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Type != AccountTypeAPIKey {
		return false
	}
	return openai_compat.UsesGeminiUpstream(a.Extra)
}
