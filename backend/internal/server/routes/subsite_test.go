package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type subsiteSettingsRecorder struct {
	service.SubsiteRepository
	service.SubsiteFinanceRepository
	userID int64
	input  service.SubsiteSettings
	query  service.SubsiteReportQuery
}

func (r *subsiteSettingsRecorder) RequestPayout(_ context.Context, uid int64, in service.SubsitePayoutRequest) error {
	r.userID = uid
	return nil
}

func (r *subsiteSettingsRecorder) ReviewPayout(_ context.Context, uid, siteID, payoutID int64, in service.SubsitePayoutReview) error {
	r.userID = uid
	if siteID != 7 || payoutID != 8 {
		return service.ErrSubsitePayoutConflict
	}
	return nil
}

func TestSubsiteFinanceRoutes(t *testing.T) {
	repo := &subsiteSettingsRecorder{}
	r := subsiteTestRouter(repo)
	const request = `{"request_id":"unique-01","amount_cny":1.12,"note":"Alice","user_id":9,"site_id":7}`
	const review = `{"decision":"paid","proof":"transfer-001","admin_id":9}`
	const payout = "/admin/subsites/7/settlements/8/review"
	const reverse = "/admin/subsites/7/orders/11/reverse"
	for _, tc := range []struct {
		token, path, body string
		status            int
	}{
		{"", "/subsites/settlements", request, 401},
		{"user", "/subsites/settlements", request, 200},
		{"user", "/subsites/settlements", `{"request_id":"unique-01","amount_cny":1.123,"note":"A"}`, 400},
		{"user", payout, review, 403},
		{"user", reverse, `{}`, 403},
		{"user", "/admin/subsites/7/orders/11/sync", "", 403},
		{"admin", payout, `{"decision":"paid","proof":"  "}`, 400},
		{"admin", payout, `{"decision":"rejected"}`, 400},
		{"admin", payout, review, 200},
		{"admin", "/admin/subsites/7/settlements/9/review", review, 409},
		{"admin", reverse, `{"kind":"partial","proof":"123","reason":"charge"}`, 400},
		{"admin", reverse, `{"kind":"refund","proof":"123"}`, 400},
	} {
		req := httptest.NewRequest("POST", "/api/v1"+tc.path, strings.NewReader(tc.body))
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token+"-token")
		}
		repo.userID = 0
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code, tc.path)
		if tc.status == 200 {
			require.EqualValues(t, 42, repo.userID)
		}
	}
}

func (r *subsiteSettingsRecorder) UpdateSettings(_ context.Context, uid int64, input service.SubsiteSettings) (*service.Subsite, error) {
	r.userID, r.input = uid, input
	return &service.Subsite{UserID: uid}, nil
}

func (r *subsiteSettingsRecorder) ReviewPaymentMode(_ context.Context, siteID int64, in service.SubsitePaymentModeReview) (*service.Subsite, error) {
	if siteID != 7 || in.PaymentModeRevision != 3 {
		return nil, service.ErrSubsitePaymentModeChanged
	}
	return &service.Subsite{ID: siteID, PaymentMode: in.PaymentMode, PaymentModeRevision: 4}, nil
}

func (r *subsiteSettingsRecorder) Operations(_ context.Context, siteID int64) (*service.SubsiteOperations, error) {
	if siteID != 7 {
		return nil, service.ErrSubsiteNotApproved
	}
	return &service.SubsiteOperations{}, nil
}

func (r *subsiteSettingsRecorder) UpdateOperations(ctx context.Context, siteID, adminID int64, in service.SubsiteOperationUpdate) (*service.SubsiteOperations, error) {
	if in.Revision != 0 {
		return nil, service.ErrSubsiteOperationsConflict
	}
	r.userID = adminID
	return r.Operations(ctx, siteID)
}

func (r *subsiteSettingsRecorder) Customers(_ context.Context, uid int64, q service.SubsiteReportQuery) (*service.SubsiteCustomerPage, error) {
	r.userID, r.query = uid, q
	return &service.SubsiteCustomerPage{}, nil
}

func (r *subsiteSettingsRecorder) SetCustomerStatus(_ context.Context, uid, id int64, status string) error {
	if uid != 42 || id != 7 {
		return service.ErrSubsiteCustomer
	}
	return nil
}

func (r *subsiteSettingsRecorder) MemberUsage(_ context.Context, uid, id int64, q service.SubsiteReportQuery) (*service.SubsiteUsagePage, error) {
	if uid != 42 || id != 7 {
		return nil, service.ErrSubsiteCustomer
	}
	r.query = q
	return &service.SubsiteUsagePage{}, nil
}

func subsiteTestRouter(repo *subsiteSettingsRecorder) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &handler.Handlers{Admin: &handler.AdminHandlers{}, Subsite: handler.NewSubsiteHandler(service.NewSubsiteService(repo), nil)}
	audit := middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() })
	jwt := middleware.JWTAuthMiddleware(func(c *gin.Context) {
		if c.GetHeader("Authorization") == "" {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
		c.Next()
	})
	RegisterUserRoutes(r.Group("/api/v1"), h, jwt, audit, nil, nil)
	RegisterStorefrontRoutes(r.Group("/api/v1"), h.Subsite, h.ModelPlaza, jwt, audit, nil, nil, nil)
	admin := middleware.AdminAuthMiddleware(func(c *gin.Context) {
		if c.GetHeader("Authorization") != "Bearer admin-token" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
		c.Next()
	})
	stepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() })
	RegisterAdminRoutes(r.Group("/api/v1"), h, admin, audit, stepUp, nil, nil)
	return r
}

func TestSubsitePaymentModeReviewRoute(t *testing.T) {
	r := subsiteTestRouter(&subsiteSettingsRecorder{})
	const approved = `{"payment_mode":"independent","payment_mode_revision":3,"decision":"approved"}`
	for _, tc := range []struct {
		token, body string
		want        int
	}{
		{"user-token", approved, 403},
		{"admin-token", `{"payment_mode":"independent","decision":"approved"}`, 400},
		{"admin-token", `{"payment_mode":"unknown","decision":"approved","payment_mode_revision":3}`, 400},
		{"admin-token", `{"payment_mode":"platform","decision":"pending","payment_mode_revision":3}`, 400},
		{"admin-token", `{"payment_mode":"independent","decision":"approved","payment_mode_revision":1}`, 409},
		{"admin-token", approved, 200},
	} {
		req := httptest.NewRequest("POST", "/api/v1/admin/subsites/7/payment-mode/review", strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.want, w.Code, tc.body)
		if tc.want == http.StatusOK {
			require.Contains(t, w.Body.String(), `"payment_mode":"independent"`)
			require.Contains(t, w.Body.String(), `"payment_mode_revision":4`)
		}
	}
}

func TestSubsiteOperationsRoute(t *testing.T) {
	repo := &subsiteSettingsRecorder{}
	r := subsiteTestRouter(repo)
	const valid = `{"revision":0,"paused":false,"api_disabled":false,"registration_disabled":false,"recharge_disabled":true,"independent_allowed":false,"daily_limit_usd":0,"low_supply_usd":10,"rates":[{"group_id":1,"supply":1}],"reason":"Hold","admin_id":999}`
	for _, tc := range []struct {
		token, body string
		want        int
	}{
		{"user-token", valid, 403},
		{"admin-token", strings.Replace(valid, `"paused":false,`, "", 1), 400},
		{"admin-token", strings.Replace(valid, `"revision":0`, `"revision":null`, 1), 400},
		{"admin-token", strings.Replace(valid, `"revision":0`, `"revision":1`, 1), 409},
		{"admin-token", strings.Replace(valid, `"low_supply_usd":10`, `"low_supply_usd":0.001`, 1), 400},
		{"admin-token", strings.Replace(valid, `"Hold"`, `"  "`, 1), 400},
		{"admin-token", valid, 200},
	} {
		req := httptest.NewRequest("PUT", "/api/v1/admin/subsites/7/operations", strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.want, w.Code, tc.body)
	}
	require.EqualValues(t, 42, repo.userID)
}

func TestSubsiteRoutesUseAuthenticatedOwnerAndRequireAdminForReviews(t *testing.T) {
	repo := &subsiteSettingsRecorder{}
	r := subsiteTestRouter(repo)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/subsites/me", 401},
		{"GET", "/subsites/settlements", 401},
		{"GET", "/admin/subsites/7/settlements", 403},
		{"GET", "/admin/subsites/7/orders", 403},
		{"POST", "/subsites/apply", 401},
		{"PUT", "/subsites/settings", 401},
		{"PUT", "/subsites/brand", 401},
		{"PUT", "/subsites/pricing", 401},
		{"PUT", "/subsites/payment-mode", 401},
		{"POST", "/subsites/invites", 401},
		{"POST", "/subsites/invites/preview", 401},
		{"PUT", "/subsites/customers/7/label", 401},
		{"POST", "/subsites/join", 401},
		{"GET", "/subsites/memberships", 401},
		{"POST", "/subsites/memberships/7/keys", 401},
		{"GET", "/subsites/memberships/7/usage", 401},
		{"GET", "/subsites/customers", 401},
		{"PUT", "/subsites/customers/7/status", 401},
		{"GET", "/subsites/usage", 401},
		{"GET", "/admin/subsites", 403},
		{"GET", "/admin/subsites/1/operations", 403},
		{"PUT", "/admin/subsites/1/operations", 403},
		{"POST", "/admin/subsites/1/review", 403},
		{"POST", "/admin/subsites/1/payment-mode/review", 403},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, "/api/v1"+tc.path, nil))
		require.Equal(t, tc.want, w.Code, tc.path)
	}
	w := httptest.NewRecorder()
	body := `{"user_id":17,"name":"Example","rates":[{"group_id":1,"retail":1.5}]}`
	req := httptest.NewRequest("PUT", "/api/v1/subsites/settings", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer user-token")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.EqualValues(t, 42, repo.userID)
	require.Equal(t, []service.SubsiteRetail{{GroupID: 1, Retail: 1.5}}, repo.input.Rates)
}

func TestSubsiteCustomerRoutesScopeIdentityAndUsage(t *testing.T) {
	repo := &subsiteSettingsRecorder{}
	r := subsiteTestRouter(repo)
	request := func(method, path, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/subsites"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer user-token")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, path)
	}
	request("GET", "/customers?user_id=17&search=team", "", 200)
	require.EqualValues(t, 42, repo.userID)
	require.Equal(t, service.SubsiteReportQuery{Days: 30, Page: 1, PageSize: 20, Search: "team"}, repo.query)
	request("GET", "/memberships/7/usage?customer_id=99&days=90&page=2&page_size=5", "", 200)
	require.Equal(t, service.SubsiteReportQuery{CustomerID: 7, Days: 90, Page: 2, PageSize: 5}, repo.query)
	request("GET", "/memberships/99/usage?customer_id=7", "", 404)
	request("PUT", "/customers/7/status", `{"status":"paused","user_id":17,"customer_id":99}`, 200)
	request("PUT", "/customers/99/status", `{"status":"active","customer_id":7}`, 404)
	request("PUT", "/customers/7/status", `{"status":"deleted"}`, 400)
	request("GET", "/usage?days=1", "", 400)
	request("GET", "/customers?page_size=101", "", 400)
	request("GET", "/customers?page=NaN", "", 400)
	request("POST", "/memberships/0/keys", `{"group_id":1}`, 400)
	request("POST", "/memberships/7/keys", `{"group_id":-1}`, 400)
	request("POST", "/invites/preview", `{"token":"bad"}`, 400)
	request("PUT", "/customers/7/label", `{"label":" "}`, 400)
	request("POST", "/join", `{"token":"bad"}`, 400)
	request("POST", "/invites", `{"label":" "}`, 400)
}
