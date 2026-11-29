package routes

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"be-prims/database"
	"be-prims/middleware"
	"be-prims/models"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func dryRunSecurityDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlserver.Open("sqlserver://localhost?database=security_test"), &gorm.Config{
		DryRun: true, DisableAutomaticPing: true, Logger: logger.Discard,
	})
	mustCompanyOK(t, err)
	pool, err := db.DB()
	mustCompanyOK(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	mustCompanyOK(t, db.Callback().Query().After("gorm:query").Register("test:active_company", func(tx *gorm.DB) {
		if c, ok := tx.Statement.Dest.(*models.Company); ok {
			c.Status = models.StatusActive
		}
	}))
	return db
}

func TestSecurityRateLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("TRUSTED_PROXIES", "")
	t.Setenv("JWT_SECRET", "security-test-rate-secret")
	t.Setenv("CORS_ALLOWED_ORIGIN", "https://prims.example.test")
	engine := gin.New()
	mustCompanyOK(t, SetupRouter(engine, dryRunSecurityDB(t), nil))
	token := func(id uint) string {
		jwt, _, err := middleware.GenerateToken(middleware.AuthClaims{UserID: id, CompanyID: 1, Role: models.RoleAdminAnper})
		mustCompanyOK(t, err)
		return jwt
	}
	request := func(method, path, bearer, ip string, forwarded int, want int) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(`{"badge_number":"missing","password":"bad","company_id":1}`))
		req.RemoteAddr = ip + ":1122"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://prims.example.test")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", forwarded))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", path, rec.Code, want, rec.Body)
		}
		for name, value := range map[string]string{
			"X-Content-Type-Options": "nosniff", "X-Frame-Options": "SAMEORIGIN", "X-XSS-Protection": "1; mode=block",
			"Referrer-Policy": "strict-origin-when-cross-origin", "Access-Control-Allow-Origin": "https://prims.example.test",
		} {
			if rec.Header().Get(name) != value {
				t.Errorf("%s: %q, want %q", name, rec.Header().Get(name), value)
			}
		}
		if want == 429 && (rec.Header().Get("Retry-After") != "60" || !strings.Contains(rec.Body.String(), middleware.RateLimitMessage)) {
			t.Fatalf("wrong rate limit response: %v %s", rec.Header(), rec.Body)
		}
	}
	for i := 1; i <= 5; i++ {
		request("POST", "/api/v1/auth/login", "", "198.51.100.1", i, 401)
	}
	request("POST", "/api/v1/auth/login", "", "198.51.100.1", 6, 429)
	request("POST", "/api/v1/auth/login", "", "198.51.100.2", 6, 401)
	user1, user2 := token(1), token(2)
	const download = "/api/v1/portal/documents/aaaaaaaa-0000-0000-0000-000000000001/download"
	for range 15 {
		request("GET", download, user1, "198.51.100.1", 1, 403)
	}
	request("GET", download, token(1), "198.51.100.2", 1, 429)
	request("GET", download, user2, "198.51.100.1", 1, 403)
	for range 5 {
		request("POST", "/api/v1/document", user1, "198.51.100.1", 1, 415)
		request("POST", "/api/v1/documents/upload", user1, "198.51.100.2", 1, 415)
	}
	request("POST", "/api/v1/documents/upload", user1, "198.51.100.2", 1, 429)
	for range 60 {
		request("GET", "/api/v1/missing", "", "198.51.100.3", 1, 404)
	}
	request("GET", "/api/v1/missing", "", "198.51.100.3", 1, 429)
}

func TestSecuritySQLServer(t *testing.T) {
	dsn := os.Getenv("PRIMS_TEST_SQLSERVER_URL")
	if dsn == "" {
		t.Skip("set PRIMS_TEST_SQLSERVER_URL to an empty, disposable SQL Server test database")
	}
	gin.SetMode(gin.TestMode)
	t.Setenv("JWT_SECRET", "security-integration-test-secret")
	db, err := gorm.Open(sqlserver.Open(dsn), &gorm.Config{Logger: logger.Discard})
	mustCompanyOK(t, err)
	pool, err := db.DB()
	mustCompanyOK(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	tx := db.Begin()
	mustCompanyOK(t, tx.Error)
	t.Cleanup(func() { mustCompanyOK(t, tx.Rollback().Error) })
	mustCompanyOK(t, database.AutoMigrate(tx))
	company := models.Company{Name: "Security QA", Code: "SQA"}
	mustCompanyOK(t, tx.Create(&company).Error)
	user := models.User{CompanyID: company.Id, BadgeNumber: "qa-admin", Name: "QA", Role: models.RoleAdminAnper}
	mustCompanyOK(t, tx.Create(&user).Error)

	newRouter := func(db *gorm.DB) *gin.Engine {
		r := gin.New()
		mustCompanyOK(t, SetupRouter(r, db, nil))
		return r
	}
	router, otherInstance := newRouter(tx), newRouter(tx)
	token := func() string {
		signed, _, err := middleware.GenerateToken(middleware.AuthClaims{UserID: user.Id, CompanyID: company.Id, Role: user.Role})
		mustCompanyOK(t, err)
		return signed
	}
	bearer, second := token(), token()
	call := func(r *gin.Engine, method, path, auth, body string, want int) []byte {
		t.Helper()
		rec := requestCompanyRoute(r, method, path, auth, "application/json", strings.NewReader(body))
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}
	const raw = "<script>alert('hack')</script>"
	var category struct{ Data models.Category }
	body := call(router, "POST", "/api/v1/category", bearer, fmt.Sprintf(`{"name":%q,"description":%q,"level":2}`, raw, raw), 200)
	mustCompanyOK(t, json.Unmarshal(body, &category))
	var stored models.Category
	mustCompanyOK(t, tx.First(&stored, category.Data.Id).Error)
	if stored.Name != html.EscapeString(raw) || stored.Description == nil || *stored.Description != html.EscapeString(raw) {
		t.Fatalf("category was not escaped: %+v", stored)
	}
	doc := models.Document{UUID: "aaaaaaaa-0000-0000-0000-000000000001", CompanyID: company.Id, CategoryID: stored.Id,
		CreatedBy: user.Id, Title: html.EscapeString("QA & archive"), DocumentNumber: "QA/1", PublicationDate: time.Now()}
	mustCompanyOK(t, tx.Create(&doc).Error)
	mustCompanyOK(t, tx.Create(&models.Attachment{DocumentID: doc.Id, FilePath: "/uploads/qa.pdf"}).Error)
	private := doc
	private.Id, private.UUID, private.IsPrivate = 0, "aaaaaaaa-0000-0000-0000-000000000002", true
	mustCompanyOK(t, tx.Create(&private).Error)
	body = call(router, "GET", "/api/v1/documents?search="+url.QueryEscape("' OR '1'='1"), bearer, "", 200)
	if !strings.Contains(string(body), `"total_records":0`) {
		t.Fatalf("search did not treat input as data: %s", body)
	}
	body = call(router, "GET", "/api/v1/documents?search="+url.QueryEscape("QA & archive"), bearer, "", 200)
	if !strings.Contains(string(body), `"total_records":1`) {
		t.Fatalf("escaped title not searchable or private row appeared: %s", body)
	}
	path := "/api/v1/portal/documents/" + doc.UUID
	var view struct {
		Data struct {
			ViewToken string `json:"view_token"`
		}
	}
	mustCompanyOK(t, json.Unmarshal(call(router, "POST", path+"/view-session", bearer, "", 200), &view))
	parent, err := middleware.ParseToken(bearer)
	mustCompanyOK(t, err)
	viewer, err := middleware.ParseViewToken(view.Data.ViewToken)
	mustCompanyOK(t, err)
	if viewer.SessionID != parent.ID || viewer.ExpiresAt.Time.After(parent.ExpiresAt.Time) {
		t.Fatal("viewer token not bound to the parent session")
	}
	mustCompanyOK(t, tx.Create(&models.RevokedToken{TokenID: "expired", ExpiresAt: time.Now().Add(-time.Minute)}).Error)
	call(router, "POST", "/api/v1/auth/logout", bearer, "", 200)
	var revoked []models.RevokedToken
	mustCompanyOK(t, tx.Find(&revoked).Error)
	if len(revoked) != 1 || revoked[0].TokenID != parent.ID || !revoked[0].ExpiresAt.Equal(parent.ExpiresAt.Time) {
		t.Fatalf("unexpected revocation entries: %+v", revoked)
	}
	body = call(otherInstance, "GET", "/api/v1/auth/me", bearer, "", 401)
	if !strings.Contains(string(body), "Sesi telah berakhir, silakan login kembali") {
		t.Fatalf("missing logout rejection: %s", body)
	}
	call(otherInstance, "GET", path+"/stream", bearer, "", 401)
	call(otherInstance, "GET", path+"/stream?view_token="+url.QueryEscape(view.Data.ViewToken), "", "", 401)
	call(otherInstance, "GET", "/api/v1/auth/me", second, "", 200)
	call(newRouter(nil), "GET", "/api/v1/auth/me", second, "", 503)
}
