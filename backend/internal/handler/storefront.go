package handler

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SubsiteHandler) StoreSettings(c *gin.Context) {
	uid, ok := subsiteUserID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var result *service.StoreSettings
	var err error
	switch c.Request.Method {
	case http.MethodPut:
		var in service.StoreSettings
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSubsiteBrandBody)
		if c.ShouldBindJSON(&in) != nil {
			response.ErrorFrom(c, service.ErrSubsiteInvalid)
			return
		}
		result, err = h.sites.SaveStore(ctx, uid, in)
	case http.MethodPost:
		result, err = h.sites.VerifyStore(ctx, uid)
	default:
		result, err = h.sites.StoreSettings(ctx, uid)
	}
	if !response.ErrorFrom(c, err) {
		response.Success(c, result)
	}
}

const storeContextKey = "storefront.site"
const storeUserKey = "storefront.user"

func (h *SubsiteHandler) ResolveStore(c *gin.Context) {
	resolveStore(c, h.sites.ResolveStore)
}

func (h *SubsiteHandler) ResolveStoreAccess(c *gin.Context) {
	resolveStore(c, h.sites.ResolveStoreAccess)
}

func resolveStore(c *gin.Context, resolve func(context.Context, string) (*service.Storefront, error)) {
	c.Header("Cache-Control", "private, no-store")
	// A browser session is host-bound. Related subdomains can be same-site but
	// must never be able to act on a different shop's behalf.
	if origin := c.GetHeader("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, c.Request.Host) || (u.Scheme != "https" && !(u.Scheme == "http" && service.StorefrontRoot() == "localhost")) {
			response.ErrorFrom(c, service.ErrSubsiteAccess)
			c.Abort()
			return
		}
	}
	if site := c.GetHeader("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		response.ErrorFrom(c, service.ErrSubsiteAccess)
		c.Abort()
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16384)
	v, err := resolve(c.Request.Context(), c.Request.Host)
	if response.ErrorFrom(c, err) {
		c.Abort()
		return
	}
	c.Set(storeContextKey, v)
	c.Next()
}
func currentStore(c *gin.Context) *service.Storefront {
	return c.MustGet(storeContextKey).(*service.Storefront)
}
func storeCookieName() string {
	if service.StorefrontRoot() == "localhost" {
		return "storefront_local"
	}
	return "__Host-storefront"
}
func storeCookie(c *gin.Context) string { v, _ := c.Cookie(storeCookieName()); return v }
func setStoreCookie(c *gin.Context, token string, age int) {
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(storeCookieName(), token, age, "/", "", service.StorefrontRoot() != "localhost", true)
}
func (h *SubsiteHandler) StoreSession(c *gin.Context) {
	user, err := h.sites.StoreSession(c.Request.Context(), currentStore(c).ID, c.Request.Host, storeCookie(c))
	if response.ErrorFrom(c, err) {
		c.Abort()
		return
	}
	c.Set(storeUserKey, user)
	c.Next()
}
func storefrontUser(c *gin.Context) (*service.StorefrontUser, bool) {
	v, _ := c.Get(storeUserKey)
	u, ok := v.(*service.StorefrontUser)
	if !ok {
		response.ErrorFrom(c, service.ErrStorefrontSession)
	}
	return u, ok
}
func (h *SubsiteHandler) StorePublic(c *gin.Context) { response.Success(c, currentStore(c)) }
func (h *SubsiteHandler) StoreMe(c *gin.Context) {
	if u, ok := storefrontUser(c); ok {
		response.Success(c, u)
	}
}
func (h *SubsiteHandler) StoreSignIn(register bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if c.ShouldBindJSON(&in) != nil {
			response.ErrorFrom(c, service.ErrSubsiteInvalid)
			return
		}
		u, token, err := h.sites.StoreLogin(c.Request.Context(), currentStore(c), c.Request.Host, in.Email, in.Password, register)
		if response.ErrorFrom(c, err) {
			return
		}
		setStoreCookie(c, token, service.StoreSessionSeconds)
		response.Success(c, u)
	}
}
func (h *SubsiteHandler) StoreLogout(c *gin.Context) {
	err := h.sites.EndStoreSession(c.Request.Context(), storeCookie(c))
	setStoreCookie(c, "", -1)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"ok": true})
	}
}
func (h *SubsiteHandler) StorePassword(c *gin.Context) {
	u, ok := storefrontUser(c)
	if !ok {
		return
	}
	var in struct {
		Password    string `json:"password"`
		NewPassword string `json:"new_password"`
	}
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	err := h.sites.ChangeStorePassword(c.Request.Context(), u, storeCookie(c), in.Password, in.NewPassword)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"ok": true})
	}
}
func (h *SubsiteHandler) StoreKeys(c *gin.Context) {
	u, ok := storefrontUser(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	switch c.Request.Method {
	case http.MethodPost:
		var in struct {
			GroupID int64 `json:"group_id"`
		}
		if c.ShouldBindJSON(&in) != nil || in.GroupID <= 0 {
			response.ErrorFrom(c, service.ErrSubsiteInvalid)
			return
		}
		key, err := h.keys.CreateSubsiteKey(ctx, u.UserID, u.ID, in.GroupID)
		if !response.ErrorFrom(c, err) {
			response.Success(c, gin.H{"id": key.ID, "name": key.Name, "key": key.Key})
		}
	case http.MethodDelete:
		id, ok := subsitePathID(c)
		if !ok {
			return
		}
		if !response.ErrorFrom(c, h.keys.Delete(ctx, id, u.UserID)) {
			response.Success(c, gin.H{"ok": true})
		}
	default:
		keys, err := h.sites.StoreKeys(ctx, u)
		if !response.ErrorFrom(c, err) {
			response.Success(c, gin.H{"items": keys})
		}
	}
}
func (h *SubsiteHandler) StoreUsage(c *gin.Context) {
	u, ok := storefrontUser(c)
	if !ok {
		return
	}
	var q service.SubsiteReportQuery
	if c.ShouldBindQuery(&q) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	page, err := h.sites.MemberUsage(c.Request.Context(), u.UserID, u.ID, q)
	if !response.ErrorFrom(c, err) {
		response.Success(c, page)
	}
}
