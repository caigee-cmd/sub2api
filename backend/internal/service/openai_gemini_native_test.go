//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func geminiNativeTestAccount(id int64) Account {
	return Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "k"},
		Extra:       map[string]any{"openai_upstream_protocol": "gemini"},
	}
}

func TestGroupAllowsGeminiNative(t *testing.T) {
	require.True(t, (&Group{Platform: PlatformOpenAI, AllowGeminiNative: true}).AllowsGeminiNative())
	require.False(t, (&Group{Platform: PlatformOpenAI}).AllowsGeminiNative())
	require.False(t, (&Group{Platform: PlatformGemini, AllowGeminiNative: true}).AllowsGeminiNative())
	require.False(t, (*Group)(nil).AllowsGeminiNative())
}

func TestFilterAccountsForGeminiNative(t *testing.T) {
	eligible := geminiNativeTestAccount(1)
	normalUpstream := geminiNativeTestAccount(2)
	normalUpstream.Extra = map[string]any{"openai_upstream_protocol": "openai"}
	noProtocol := geminiNativeTestAccount(3)
	noProtocol.Extra = nil
	oauth := geminiNativeTestAccount(4)
	oauth.Type = AccountTypeOAuth
	otherPlatform := geminiNativeTestAccount(5)
	otherPlatform.Platform = PlatformGemini

	accounts := []Account{eligible, normalUpstream, noProtocol, oauth, otherPlatform}

	require.Equal(t, accounts, filterAccountsForGeminiNative(context.Background(), accounts))

	filtered := filterAccountsForGeminiNative(WithOpenAIGeminiNative(context.Background()), accounts)
	require.Len(t, filtered, 1)
	require.Equal(t, eligible.ID, filtered[0].ID)
	require.True(t, accountAllowsGeminiNative(WithOpenAIGeminiNative(context.Background()), &eligible))
	require.False(t, accountAllowsGeminiNative(WithOpenAIGeminiNative(context.Background()), &normalUpstream))
}

func TestGatewaySchedulingPlatformMatchesAccount_GeminiNativeRequiresGeminiUpstream(t *testing.T) {
	svc := &GatewayService{}
	ctx := WithOpenAIGeminiNative(context.Background())
	eligible := geminiNativeTestAccount(1)
	normal := geminiNativeTestAccount(2)
	normal.Extra = nil

	require.True(t, svc.gatewaySchedulingPlatformMatchesAccount(ctx, &eligible, PlatformOpenAI, false))
	require.False(t, svc.gatewaySchedulingPlatformMatchesAccount(ctx, &normal, PlatformOpenAI, false))
	// 未标记 Gemini 原生入口时保持原平台匹配语义。
	require.True(t, svc.gatewaySchedulingPlatformMatchesAccount(context.Background(), &normal, PlatformOpenAI, false))
}

func TestGeminiModelsSourceForContext_OpenAIGeminiNative(t *testing.T) {
	ctx := WithOpenAIGeminiNative(context.Background())
	platform, accepts := geminiModelsSourceForContext(ctx)
	require.Equal(t, PlatformOpenAI, platform)
	eligible := geminiNativeTestAccount(1)
	normal := geminiNativeTestAccount(2)
	normal.Extra = nil
	require.True(t, accepts(&eligible))
	require.False(t, accepts(&normal))

	platform, accepts = geminiModelsSourceForContext(context.Background())
	require.Equal(t, PlatformGemini, platform)
	require.False(t, accepts(&eligible))
	require.True(t, accepts(&Account{Platform: PlatformGemini}))
}

func TestGeminiImageGenerationDenied_OpenAIGeminiNativeGroup(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"a cat"}]}],"generationConfig":{"responseModalities":["IMAGE"]}}`)
	group := &Group{Platform: PlatformOpenAI, AllowGeminiNative: true}
	require.True(t, GeminiImageGenerationDenied(group, body, "gemini-3-pro-image"))

	group.AllowImageGeneration = true
	require.False(t, GeminiImageGenerationDenied(group, body, "gemini-3-pro-image"))

	group.AllowImageGeneration = false
	group.AllowGeminiNative = false
	require.False(t, GeminiImageGenerationDenied(group, body, "gemini-3-pro-image"))
}

func TestSanitizeGroupGeminiNativeFields(t *testing.T) {
	openai := &Group{Platform: PlatformOpenAI, AllowGeminiNative: true}
	sanitizeGroupGeminiNativeFields(openai)
	require.True(t, openai.AllowGeminiNative)

	gemini := &Group{Platform: PlatformGemini, AllowGeminiNative: true}
	sanitizeGroupGeminiNativeFields(gemini)
	require.False(t, gemini.AllowGeminiNative)

	composite := &Group{Platform: PlatformComposite, AllowGeminiNative: true}
	sanitizeGroupGeminiNativeFields(composite)
	require.False(t, composite.AllowGeminiNative)
}

func TestGeminiModelsEndpoints_OpenAIGeminiNativeSelectsEligibleAccount(t *testing.T) {
	groupID := int64(47)
	normal := Account{ID: 131, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "normal"}}
	mapped := Account{
		ID:          200,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "mapped", "model_mapping": map[string]any{"gemini-4-argon": "gemini-4-argon-upstream"}},
		Extra:       map[string]any{"openai_upstream_protocol": "gemini"},
	}
	ctx := WithOpenAIGeminiNative(context.Background())

	svc := newGeminiModelsEndpointsTestService([]Account{normal, mapped}, nil)
	ids, err := svc.DeclaredModelIDs(ctx, &groupID)
	require.NoError(t, err)
	require.Equal(t, []string{"gemini-4-argon"}, ids)

	unmapped := Account{
		ID:          201,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "unmapped"},
		Extra:       map[string]any{"openai_upstream_protocol": "gemini"},
	}
	svc = newGeminiModelsEndpointsTestService([]Account{normal, unmapped}, nil)
	account, err := svc.SelectAccountForModelsEndpoints(ctx, &groupID)
	require.NoError(t, err)
	require.Equal(t, unmapped.ID, account.ID)
}
