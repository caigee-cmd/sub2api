package service

import "context"

// openAIGeminiNativeContextKey 标记当前请求是 OpenAI 分组入口上的 Gemini 原生 API（/v1beta）请求。
// 该标记只影响选号：在 OpenAI 分组内只允许选择配置了 Gemini 上游协议的 API Key 账号。
type openAIGeminiNativeContextKey struct{}

// WithOpenAIGeminiNative 标记请求来自 OpenAI 分组的 Gemini 原生 API 入口。
func WithOpenAIGeminiNative(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIGeminiNativeContextKey{}, true)
}

// OpenAIGeminiNativeRequested 报告当前请求是否来自 OpenAI 分组的 Gemini 原生 API 入口。
func OpenAIGeminiNativeRequested(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	requested, _ := ctx.Value(openAIGeminiNativeContextKey{}).(bool)
	return requested
}

// AllowsGeminiNative 报告该 OpenAI 分组是否启用了 Gemini 原生 API（/v1beta）入口。
func (g *Group) AllowsGeminiNative() bool {
	return g != nil && g.Platform == PlatformOpenAI && g.AllowGeminiNative
}

// filterAccountsForGeminiNative 在 Gemini 原生入口下只保留 OpenAI API Key 且上游协议为 Gemini 的账号。
func filterAccountsForGeminiNative(ctx context.Context, accounts []Account) []Account {
	if !OpenAIGeminiNativeRequested(ctx) {
		return accounts
	}
	filtered := make([]Account, 0, len(accounts))
	for i := range accounts {
		if accounts[i].UsesGeminiUpstream() {
			filtered = append(filtered, accounts[i])
		}
	}
	return filtered
}

// accountAllowsGeminiNative 报告账号是否可用于当前 Gemini 原生入口请求。
func accountAllowsGeminiNative(ctx context.Context, account *Account) bool {
	if !OpenAIGeminiNativeRequested(ctx) {
		return true
	}
	return account != nil && account.UsesGeminiUpstream()
}
