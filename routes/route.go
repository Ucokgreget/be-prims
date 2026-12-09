package routes

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"

	"be-prims/audit"
	"be-prims/controllers"
	"be-prims/middleware"
	"be-prims/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func SetupRouter(router *gin.Engine, db *gorm.DB, accessLog *audit.Recorder) error {
	var proxies []string
	for _, value := range strings.Split(os.Getenv("TRUSTED_PROXIES"), ",") {
		if proxy := strings.TrimSpace(value); proxy != "" {
			proxies = append(proxies, proxy)
		}
	}
	if err := router.SetTrustedProxies(proxies); err != nil {
		return err
	}
	router.RedirectTrailingSlash = false // Gin's automatic redirects skip middleware.
	router.Use(func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "SAMEORIGIN")
		c.Header("X-XSS-Protection", "1; mode=block")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	})
	if origin := strings.TrimSpace(os.Getenv("CORS_ALLOWED_ORIGIN")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			origin != u.Scheme+"://"+u.Host || strings.Contains(u.Host, "*") {
			return errors.New("CORS_ALLOWED_ORIGIN harus satu origin HTTP(S) tanpa path, trailing slash, atau wildcard")
		}
		// Pasang di engine agar preflight ditangani sebelum Gin mengembalikan 404.
		router.Use(func(c *gin.Context) {
			c.Writer.Header().Add("Vary", "Origin")
			if c.GetHeader("Origin") == origin {
				c.Header("Access-Control-Allow-Origin", origin)
				if c.Request.Method == http.MethodOptions && c.GetHeader("Access-Control-Request-Method") != "" {
					c.Header("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE")
					c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization, X-View-Token")
					c.AbortWithStatus(http.StatusNoContent)
					return
				}
			}
			c.Next()
		})
	}
	router.Use(middleware.APIRateLimit())
	api := router.Group("/api/v1")
	bearer, activeSession := middleware.AuthMiddleware(), middleware.RequireActiveSession(db)
	activeCompany := middleware.RequireActiveCompany(db)

	api.GET("/company", controllers.GetAllCompany(db))
	api.GET("/company/:id", controllers.GetCompanyByID(db))

	auth := api.Group("/auth")
	auth.POST("/login", controllers.Login(db))
	auth.GET("/me", bearer, activeSession, activeCompany, controllers.Me(db))
	auth.POST("/force-change-password", bearer, activeSession, activeCompany, controllers.ForceChangePassword(db))
	auth.POST("/logout", bearer, activeSession, middleware.Logout(db))

	superadmin := api.Group("/superadmin", bearer, activeSession, middleware.RequireRole(models.RoleSuperAdmin))
	superadmin.GET("/companies", controllers.ListCompanies(db))
	superadmin.POST("/companies", controllers.CreateCompany(db))
	superadmin.PUT("/companies/:id", controllers.UpdateCompany(db))
	superadmin.PATCH("/companies/:id/status", controllers.UpdateCompanyStatus(db))

	superadmin.GET("/user", controllers.ListSuperadminUsers(db))
	superadmin.GET("/anper-admins", controllers.GetAllAdminAnper(db))
	superadmin.POST("/anper-admins", controllers.CreateAdminAnper(db))
	superadmin.PUT("/anper-admins/:id", controllers.UpdateAdminAnper(db))
	superadmin.PATCH("/anper-admins/:id/reset-password", controllers.AdminAnperResetPassword(db))
	superadmin.PATCH("/anper-admins/:id/status", controllers.UpdateAdminAnperStatus(db))

	superadmin.GET("/dashboard-stats", controllers.GetDashboardStatistic(db))
	superadmin.GET("/audit-logs", controllers.GetAuditLogs(db))

	// User management — ADMIN_ANPER only, tenant-scoped
	admin := api.Group("",
		bearer, activeSession, middleware.RequireRole(models.RoleAdminAnper), activeCompany,
	)
	admin.GET("/users", controllers.ListUsers(db))
	admin.POST("/users", controllers.CreateUser(db))
	admin.PATCH("/users/:id/status", controllers.UpdateUserStatus(db))
	admin.GET("/departments", controllers.ListDepartments(db))

	admin.GET("/category", controllers.GetAllCategory(db))
	admin.GET("/category/:id", controllers.GetCategoryById(db))
	admin.POST("/category", controllers.CreateCategory(db))
	admin.PATCH("/category/:id", controllers.UpdateCategory(db))
	admin.DELETE("/category/:id", controllers.DeleteCategory(db))

	upload := controllers.CreateDocument(db)
	admin.POST("/document", upload)
	admin.POST("/documents/upload", upload)
	admin.GET("/document", controllers.GetAllDocumentByCompany(db))
	admin.GET("/document/:id", controllers.GetDocumentByIdByCompany(db))
	admin.PATCH("/document/:id", controllers.UpdateDocument(db))
	admin.PATCH("/document/:id/status", controllers.UpdateDocumentStatus(db))
	admin.DELETE("/document/:id", controllers.DeleteDocument(db))

	admin.GET("/admin/documents", controllers.GetAllDocuments(db))
	api.GET("/documents", bearer, activeSession, activeCompany, controllers.GetDocumentCatalog(db))
	// US-13-BE: data panel "Views" & "Views & Downloads" (mockup hal. 6 & 7).
	api.GET("/documents/:id/access-logs", bearer, activeSession, activeCompany, controllers.GetDocumentAccessLogs(db))
	admin.GET("/admin/audit-logs", controllers.GetCompanyAuditLogs(db))
	api.GET("/audit-logs/export", bearer, activeSession, activeCompany, controllers.ExportAuditLogs(db))

	admin.GET("/tags", controllers.GetTags(db))
	admin.POST("/tags", controllers.CreateTag(db))

	admin.GET("/users/by-jabatan", controllers.GetUsersByJabatan(db))

	// BE-08: stream biner PDF TIDAK memakai AuthMiddleware karena frontend
	// (iframe/PDF.js) mengirim kredensial lewat ?view_token=; handler stream
	// sendiri yang memvalidasi view token atau Bearer JWT.
	// US-10-BE: stream mencatat satu baris VIEW ke document_access_logs secara
	// asinkron (debounce 1 menit per dokumen+user) sebelum PDF dialirkan.
	api.GET("/portal/documents/:uuid/stream", controllers.StreamDocumentPdf(db, accessLog))

	// Portal publikasi karyawan internal — semua role yang login
	portal := api.Group("/portal", bearer, activeSession, activeCompany)
	portal.GET("/categories", controllers.GetPortalCategories(db))
	portal.GET("/departments", controllers.ListDepartments(db))
	portal.GET("/tags", controllers.GetTags(db))
	portal.GET("/documents", controllers.GetPortalDocuments(db))
	// Didaftarkan berdampingan dengan ":uuid": Gin memprioritaskan segmen statis,
	// jadi "shared-with-me" tidak pernah jatuh ke handler detail.
	portal.GET("/documents/shared-with-me", controllers.GetSharedWithMeDocuments(db))
	portal.GET("/documents/:uuid", controllers.GetPortalDocumentDetail(db))
	portal.POST("/documents/:uuid/view-session", controllers.CreateDocumentViewSession(db))
	// US-11-BE: unduh PDF berstempel watermark identitas pengunduh (in-memory).
	// US-12-BE: setiap unduhan sukses mencatat satu baris DOWNLOAD secara
	// sinkron (tanpa debounce recorder VIEW).
	portal.GET("/documents/:uuid/download", controllers.DownloadDocumentPdf(db))
	return nil
}
