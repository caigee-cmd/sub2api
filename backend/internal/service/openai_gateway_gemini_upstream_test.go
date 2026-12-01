package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiProtocolUpstream struct {
	path   string
	apiKey string
	body   string
}

func (u *geminiProtocolUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.path = req.URL.String()
	u.apiKey = req.Header.Get("x-goog-api-key")
	payload, _ := io.ReadAll(req.Body)
	u.body = string(payload)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: io.NopCloser(strings.NewReader(
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`,
		)),
	}, nil
}

func (u *geminiProtocolUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func geminiProtocolAccount() *Account {
	return &Account{
		ID:       7,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "gemini-key",
			"base_url": "https://generativelanguage.googleapis.com",
		},
		Extra: map[string]any{"openai_upstream_protocol": "gemini"},
	}
}

func geminiProtocolService(upstream HTTPUpstream) *OpenAIGatewayService {
	return &OpenAIGatewayService{
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		httpUpstream: upstream,
	}
}

func geminiProtocolContext(method, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	return c, rec
}

func TestUsesGeminiUpstreamOnlyForOpenAIAPIKey(t *testing.T) {
	account := geminiProtocolAccount()
	require.True(t, account.UsesGeminiUpstream())

	account.Extra = nil
	require.False(t, account.UsesGeminiUpstream())

	account.Extra = map[string]any{"openai_upstream_protocol": "openai"}
	require.False(t, account.UsesGeminiUpstream())

	account.Extra = map[string]any{"openai_upstream_protocol": "gemini"}
	account.Platform = PlatformGemini
	require.False(t, account.UsesGeminiUpstream())
}

func TestOpenAIGeminiUpstreamChatMessagesAndResponses(t *testing.T) {
	cases := []struct {
		name string
		path string
		body string
		want string
	}{
		{
			name: "chat",
			path: "/v1/chat/completions",
			body: `{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`,
			want: "choices",
		},
		{
			name: "messages",
			path: "/v1/messages",
			body: `{"model":"gemini-2.5-flash","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
			want: "content",
		},
		{
			name: "responses",
			path: "/v1/responses",
			body: `{"model":"gemini-2.5-flash","input":"hi"}`,
			want: "output",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &geminiProtocolUpstream{}
			svc := geminiProtocolService(upstream)
			c, rec := geminiProtocolContext(http.MethodPost, tc.path, tc.body)
			account := geminiProtocolAccount()
			var err error
			switch tc.name {
			case "chat":
				_, err = svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(tc.body), "", "")
			case "messages":
				_, err = svc.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(tc.body), "", "")
			default:
				_, err = svc.Forward(c.Request.Context(), c, account, []byte(tc.body))
			}
			require.NoError(t, err)
			require.Contains(t, upstream.path, ":generateContent")
			require.Contains(t, upstream.path, "gemini-2.5-flash")
			require.Equal(t, "gemini-key", upstream.apiKey)
			require.Contains(t, upstream.body, "hi")
			require.Contains(t, rec.Body.String(), tc.want)
			require.Contains(t, rec.Body.String(), "ok")
		})
	}
}
