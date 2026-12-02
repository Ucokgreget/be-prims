package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"be-prims/middleware"
	"be-prims/models"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestListSuperadminUsers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("JWT_SECRET", "superadmin-user-list-test-secret")
	db := dryRunSecurityDB(t)
	var userQueries []string
	// ponytail: DryRun checks SQL and HTTP behavior; use SQL Server integration to verify real row retrieval.
	mustCompanyOK(t, db.Callback().Query().After("gorm:query").Register("test:superadmin_users", func(tx *gorm.DB) {
		if tx.Statement.Table != "users" {
			return
		}
		userQueries = append(userQueries, tx.Statement.SQL.String())
		if count, ok := tx.Statement.Dest.(*int64); ok {
			*count, tx.RowsAffected = 6, 1
			return
		}
		tx.AddError(json.Unmarshal([]byte(`[
			{"id":3,"role":"SUPERADMIN","company_id":1},
			{"id":2,"role":"ADMIN_ANPER","company_id":1},
			{"id":1,"role":"KARYAWAN","company_id":2}
		]`), tx.Statement.Dest))
	}))
	engine := gin.New()
	mustCompanyOK(t, SetupRouter(engine, db, nil))

	for _, tc := range []struct {
		role, query string
		want        int
	}{
		{"", "", http.StatusUnauthorized},
		{models.RoleAdminAnper, "", http.StatusForbidden},
		{models.RoleKaryawan, "", http.StatusForbidden},
		{models.RoleSuperAdmin, "?limit=0", http.StatusBadRequest},
		{models.RoleSuperAdmin, "?page=2147483648", http.StatusBadRequest},
		{models.RoleSuperAdmin, "?page=2&limit=3", http.StatusOK},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/superadmin/user"+tc.query, nil)
		if tc.role != "" {
			token, _, err := middleware.GenerateToken(middleware.AuthClaims{UserID: 9001, CompanyID: 1, Role: tc.role})
			mustCompanyOK(t, err)
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("role %q, query %q: status = %d, want %d: %s", tc.role, tc.query, w.Code, tc.want, w.Body)
		}
		if tc.want != http.StatusOK {
			if len(userQueries) != 0 {
				t.Fatalf("unexpected user queries for %q %q: %v", tc.role, tc.query, userQueries)
			}
			continue
		}
		var result struct {
			Status string `json:"status"`
			Data   []struct {
				Role      string `json:"role"`
				CompanyID uint   `json:"company_id"`
			} `json:"data"`
			Pagination map[string]int `json:"pagination"`
		}
		mustCompanyOK(t, json.Unmarshal(w.Body.Bytes(), &result))
		if result.Status != "success" || len(result.Data) != 3 || result.Data[0].Role != models.RoleSuperAdmin ||
			result.Data[1].Role != models.RoleAdminAnper || result.Data[2].Role != models.RoleKaryawan || result.Data[2].CompanyID != 2 ||
			result.Pagination["current_page"] != 2 || result.Pagination["limit"] != 3 || result.Pagination["total"] != 6 ||
			w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "password") {
			t.Fatalf("unexpected user list: %s", w.Body)
		}
	}
	if len(userQueries) != 2 || strings.Contains(strings.Join(userQueries, " "), " WHERE ") ||
		strings.Contains(userQueries[0], "OFFSET") || strings.Contains(userQueries[1], "password") ||
		!strings.Contains(userQueries[1], "ORDER BY created_at DESC, id DESC OFFSET 3 ROWS FETCH NEXT 3 ROWS ONLY") {
		t.Fatalf("unexpected SQL: %v", userQueries)
	}
}
