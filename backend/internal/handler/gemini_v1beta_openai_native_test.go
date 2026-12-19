//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func geminiNativeHandlerContext(t *testing.T, method, path string, allow bool, modelAction string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(method, path, nil)
	c.Request = req
	if modelAction != "" {
		c.Params = gin.Params{{Key: "modelAction", Value: modelAction}}
	}
	groupID := int64(47)
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID:      1,
		GroupID: &groupID,
		Group: &service.Group{
			ID:                groupID,
			Platform:          service.PlatformOpenAI,
			AllowGeminiNative: allow,
		},
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
	return c, rec
}

func TestGeminiV1BetaModels_OpenAIGroupRequiresAllowGeminiNative(t *testing.T) {
	c, rec := geminiNativeHandlerContext(t, http.MethodPost, "/v1beta/models/gemini-4-argon:generateContent", false, "/gemini-4-argon:generateContent")
	(&GatewayHandler{}).GeminiV1BetaModels(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "API key group platform is not gemini")

	// 开启开关后通过平台准入门；这里用非法 modelAction 让它在解析路径处返回 404，证明已越过平台门。
	c, rec = geminiNativeHandlerContext(t, http.MethodPost, "/v1beta/models/bad", true, "/bad")
	(&GatewayHandler{}).GeminiV1BetaModels(c)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.NotContains(t, rec.Body.String(), "API key group platform is not gemini")
}

func TestGeminiV1BetaGetModel_OpenAIGroupRequiresAllowGeminiNative(t *testing.T) {
	c, rec := geminiNativeHandlerContext(t, http.MethodGet, "/v1beta/models/gemini-4-argon", false, "")
	c.Params = gin.Params{{Key: "model", Value: "gemini-4-argon"}}
	(&GatewayHandler{}).GeminiV1BetaGetModel(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "API key group platform is not gemini")

	// 开启开关后通过平台准入门；这里用缺少 model 参数让它在后续校验处返回 400，证明已越过平台门。
	c, rec = geminiNativeHandlerContext(t, http.MethodGet, "/v1beta/models/", true, "")
	(&GatewayHandler{}).GeminiV1BetaGetModel(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "Missing model in URL")
	require.NotContains(t, rec.Body.String(), "API key group platform is not gemini")
}
