package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSubsiteGatewayScope(t *testing.T) {
	t.Setenv("SUBSITE_ROOT_DOMAIN", "example.test")
	t.Setenv("SUBSITE_PRIMARY_HOSTS", "api.example.test")
	config := &config.Config{}
	key := &service.APIKey{}
	engine := gin.New()
	serve := func(c *gin.Context) {
		if status, _, _ := checkSubsiteGateway(c, config, key); status != 0 {
			c.AbortWithStatus(status)
			return
		}
		c.Status(204)
	}
	engine.GET("/v1/usage", serve)
	engine.GET("/v1/responses", serve)
	engine.POST("/v1/responses", serve)
	engine.POST("/v1/images/batches", serve)
	engine.POST("/v1beta/models/*modelAction", serve)
	request := func(method, host, path string, expected int) {
		t.Helper()
		response := httptest.NewRecorder()
		req := httptest.NewRequest(method, "https://"+host+path, nil)
		engine.ServeHTTP(response, req)
		require.Equal(t, expected, response.Code, host+path)
	}
	const main, store, other, verified = "api.example.test", "shop.example.test", "other.example.test", "shop.example.net"
	request(http.MethodPost, main, "/v1/responses", 204)
	request(http.MethodPost, store, "/v1/responses", 401)
	request(http.MethodPost, verified, "/v1/responses", 401)
	key.Subsite = &service.SubsiteKeyBilling{Slug: "shop", SupplyBalance: 10, CustomDomain: verified}
	request(http.MethodPost, main, "/v1/responses", 401)
	request(http.MethodPost, other, "/v1/responses", 401)
	request(http.MethodPost, store, "/v1/responses", 204)
	request(http.MethodPost, verified, "/v1beta/models/model:generateContent", 204)
	request(http.MethodPost, store, "/v1/images/batches", 403)
	request(http.MethodGet, store, "/v1/responses", 403)
	key.Subsite.SupplyBalance = -1
	request(http.MethodPost, store, "/v1/responses", 403)
	request(http.MethodGet, store, "/v1/usage", 204)
	key.Subsite.PlatformBalance = 10
	request(http.MethodPost, store, "/v1/responses", 204)
}
