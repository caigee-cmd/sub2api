package routes

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/middleware"
	panel "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// Keep independent store cookies out of primary-account and MCP routes.
func RegisterStorefrontRoutes(v1 *gin.RouterGroup, h *handler.SubsiteHandler, plaza *handler.ModelPlazaHandler, jwt panel.JWTAuthMiddleware, audit panel.AuditLogMiddleware, settings *service.SettingService, limits *panel.PanelRateLimiter, redisClient *redis.Client) {
	if h == nil {
		return
	}
	owner := v1.Group("/subsites", gin.HandlerFunc(jwt), panel.BackendModeUserGuard(settings), limits.Global(), gin.HandlerFunc(audit))
	owner.GET("/store", h.StoreSettings)
	owner.PUT("/store", h.StoreSettings)
	owner.POST("/store/verify", h.StoreSettings)
	rate := middleware.NewRateLimiter(redisClient)
	limit := func(name string, count int) gin.HandlerFunc {
		return rate.LimitWithOptions("storefront-"+name, count, time.Minute, middleware.RateLimitOptions{FailureMode: middleware.RateLimitFailClose})
	}
	owner.GET("/payment-channels", h.PaymentChannels)
	owner.PUT("/payment-mode", limit("payment-mode", 12), h.SetPaymentMode)
	owner.PUT("/payment-channels/:provider", limit("configure-payments", 12), h.PaymentChannels)
	owner.POST("/payments/:id/sync", limit("owner-sync", 30), h.SyncOwnerPayment)
	// Provider callbacks must survive a domain change, unpublishing, or logout.
	v1.POST("/storefront/payment-notify/:provider/:reference", h.SubsitePaymentNotify)
	v1.GET("/storefront/payment-notify/:provider/:reference", h.SubsitePaymentNotify)
	v1.GET("/storefront/site", limits.PublicIP(), h.ResolveStore, h.StorePublic)
	public := v1.Group("/storefront", limits.PublicIP(), h.ResolveStoreAccess)
	public.GET("/models", limit("models", 30), h.StoreModels(plaza))
	public.POST("/register", limit("register", 5), h.StoreSignIn(true))
	public.POST("/login", limit("login", 20), h.StoreSignIn(false))
	public.POST("/logout", h.StoreLogout)
	customer := public.Group("", h.StoreSession)
	customer.GET("/me", h.StoreMe)
	customer.PUT("/password", limit("password", 5), h.StorePassword)
	customer.GET("/keys", h.StoreKeys)
	customer.POST("/keys", limit("keys", 20), h.StoreKeys)
	customer.DELETE("/keys/:id", h.StoreKeys)
	customer.GET("/usage", h.StoreUsage)
	customer.GET("/payment-channels", h.StorePaymentChannels)
	customer.POST("/checkout", limit("checkout", 12), h.Checkout)
	customer.GET("/payments/:id", h.StorePayment)
	customer.POST("/payments/:id/sync", limit("payment-sync", 20), h.StorePayment)
	h.RegisterCommerceRoutes(owner, customer)
}
