package middleware

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// A key is scoped to a storefront, not just an account. Never use a request
// header provided by the client to select an alternate billing identity.
func checkSubsiteGateway(c *gin.Context, cfg *config.Config, key *service.APIKey) (int, string, string) {
	site := key.Subsite
	if site == nil {
		if service.IsPrimarySiteHost(c.Request.Host) {
			return 0, "", ""
		}
		return http.StatusUnauthorized, "INVALID_API_KEY", "Invalid API key"
	}
	if !service.MatchesSubsiteHost(c.Request.Host, site.Slug, site.CustomDomain) {
		return http.StatusUnauthorized, "INVALID_API_KEY", "Invalid API key"
	}
	if cfg.RunMode == config.RunModeSimple || !subsiteGatewayRoute(c.Request.Method, c.FullPath()) {
		return http.StatusForbidden, "ENDPOINT_UNAVAILABLE", "This endpoint is not available on this site"
	}
	// Leave access to usage history open even when the shop cannot serve requests.
	if site.PlatformBalance <= 0 && site.SupplyBalance <= 0 && c.FullPath() != "/v1/usage" {
		return http.StatusForbidden, "SITE_UNAVAILABLE", "Service unavailable. Contact site support."
	}
	return 0, "", ""
}

// Only enable routes that settle through the standard usage transaction. Job
// queues, persistent caches, realtime sessions and batch holds use other paths.
func subsiteGatewayRoute(method, path string) bool {
	path = strings.TrimPrefix(path, "/antigravity")
	path = strings.TrimPrefix(path, "/backend-api/codex")
	path = strings.TrimPrefix(path, "/v1/")
	path = strings.TrimPrefix(path, "/")
	switch method {
	case http.MethodGet:
		switch path {
		case "usage", "models", "models/:model", "v1beta/models", "v1beta/models/:model":
			return true
		}
	case http.MethodPost:
		switch path {
		case "messages", "messages/count_tokens", "responses", "responses/*subpath", "chat/completions",
			"embeddings", "images/generations", "images/edits", "v1beta/models/*modelAction", "web_search", "x_search":
			return true
		}
	}
	return false
}
