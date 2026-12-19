//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdminService_CreateGroup_GeminiNativeConfig(t *testing.T) {
	t.Run("openai keeps enabled", func(t *testing.T) {
		repo := &groupRepoStubForAdmin{}
		svc := &adminServiceImpl{groupRepo: repo}
		group, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
			Name:              "gemini-native-openai",
			Platform:          PlatformOpenAI,
			RateMultiplier:    1,
			AllowGeminiNative: true,
		})
		require.NoError(t, err)
		require.NotNil(t, group)
		require.True(t, repo.created.AllowGeminiNative)
	})

	t.Run("non-openai sanitized off", func(t *testing.T) {
		repo := &groupRepoStubForAdmin{}
		svc := &adminServiceImpl{groupRepo: repo}
		group, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
			Name:              "gemini-native-other",
			Platform:          PlatformAnthropic,
			RateMultiplier:    1,
			AllowGeminiNative: true,
		})
		require.NoError(t, err)
		require.NotNil(t, group)
		require.False(t, repo.created.AllowGeminiNative)
	})

	t.Run("conflicts with require_oauth_only", func(t *testing.T) {
		repo := &groupRepoStubForAdmin{}
		svc := &adminServiceImpl{groupRepo: repo}
		_, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
			Name:              "gemini-native-conflict",
			Platform:          PlatformOpenAI,
			RateMultiplier:    1,
			AllowGeminiNative: true,
			RequireOAuthOnly:  true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "allow_gemini_native")
		require.Nil(t, repo.created)
	})
}

func TestAdminService_UpdateGroup_GeminiNative(t *testing.T) {
	t.Run("platform change clears flag", func(t *testing.T) {
		existing := &Group{
			ID:                1,
			Name:              "gemini-native",
			Platform:          PlatformOpenAI,
			Status:            StatusActive,
			AllowGeminiNative: true,
		}
		repo := &groupRepoStubForAdmin{getByID: existing}
		svc := &adminServiceImpl{groupRepo: repo}

		group, err := svc.UpdateGroup(context.Background(), existing.ID, &UpdateGroupInput{Platform: PlatformAnthropic})
		require.NoError(t, err)
		require.NotNil(t, group)
		require.False(t, repo.updated.AllowGeminiNative)
	})

	t.Run("conflict with require_oauth_only rejected", func(t *testing.T) {
		existing := &Group{ID: 2, Name: "gemini-native-2", Platform: PlatformOpenAI, Status: StatusActive}
		repo := &groupRepoStubForAdmin{getByID: existing}
		svc := &adminServiceImpl{groupRepo: repo}
		allow, requireOAuth := true, true

		_, err := svc.UpdateGroup(context.Background(), existing.ID, &UpdateGroupInput{
			AllowGeminiNative: &allow,
			RequireOAuthOnly:  &requireOAuth,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "allow_gemini_native")
		require.Nil(t, repo.updated)
	})
}
