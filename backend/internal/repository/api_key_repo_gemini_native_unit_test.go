package repository

import (
	"context"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupEntityToService_PreservesAllowGeminiNative(t *testing.T) {
	group := &dbent.Group{
		ID:                1,
		Name:              "openai-gemini-native",
		Platform:          service.PlatformOpenAI,
		Status:            service.StatusActive,
		SubscriptionType:  service.SubscriptionTypeStandard,
		RateMultiplier:    1,
		AllowGeminiNative: true,
	}
	got := groupEntityToService(group)
	require.NotNil(t, got)
	require.True(t, got.AllowGeminiNative)
}

func TestAPIKeyRepository_GetByKeyForAuth_PreservesAllowGeminiNative_SQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "getbykey-auth-gemini-native-unit@test.com")

	group, err := client.Group.Create().
		SetName("g-auth-gemini-native-unit").
		SetPlatform(service.PlatformOpenAI).
		SetStatus(service.StatusActive).
		SetSubscriptionType(service.SubscriptionTypeStandard).
		SetRateMultiplier(1).
		SetAllowGeminiNative(true).
		Save(ctx)
	require.NoError(t, err)

	key := &service.APIKey{
		UserID:  user.ID,
		Key:     "sk-getbykey-auth-gemini-native-unit",
		Name:    "Gemini Native Key Unit",
		GroupID: &group.ID,
		Status:  service.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, key))

	got, err := repo.GetByKeyForAuth(ctx, key.Key)
	require.NoError(t, err)
	require.NotNil(t, got.Group)
	require.True(t, got.Group.AllowGeminiNative, "allow_gemini_native 必须进入认证投影")
}
