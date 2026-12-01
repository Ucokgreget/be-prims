package routes

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"be-prims/database"
	"be-prims/middleware"
	"be-prims/models"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
)

func TestUnifiedLoginSQLServer(t *testing.T) {
	dsn := os.Getenv("PRIMS_TEST_SQLSERVER_URL")
	if dsn == "" {
		t.Skip("set PRIMS_TEST_SQLSERVER_URL to an empty, disposable SQL Server test database")
	}
	gin.SetMode(gin.TestMode)
	t.Setenv("JWT_SECRET", "unified-login-integration-test-secret")
	db, err := gorm.Open(sqlserver.Open(dsn), &gorm.Config{})
	mustCompanyOK(t, err)
	pool, err := db.DB()
	mustCompanyOK(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	tx := db.Begin()
	mustCompanyOK(t, tx.Error)
	t.Cleanup(func() { mustCompanyOK(t, tx.Rollback().Error) })
	mustCompanyOK(t, database.AutoMigrate(tx))

	a := models.Company{Code: "SMR", Name: "PT Sri Melamin Rejeki", AuthVersion: 3}
	b := models.Company{Code: "PAL", Name: "PT Pusri Agro Lestari"}
	inactive := models.Company{Code: "OFF", Name: "PT Nonaktif", Status: models.StatusInactive}
	for _, company := range []*models.Company{&a, &b, &inactive} {
		mustCompanyOK(t, tx.Create(company).Error)
	}
	department := models.Department{CompanyID: inactive.Id, Name: "Legacy Holding"}
	mustCompanyOK(t, tx.Create(&department).Error)
	makeUser := func(badge, password, role, status string, company uint, dept *uint) uint {
		t.Helper()
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
		mustCompanyOK(t, err)
		user := models.User{BadgeNumber: badge, Password: string(hash), Role: role, Status: status, CompanyID: company, DepartmentID: dept}
		mustCompanyOK(t, tx.Create(&user).Error)
		return user.Id
	}
	globalID := makeUser("holding", "holding-pass", models.RoleSuperAdmin, models.StatusActive, inactive.Id, &department.Id)
	employeeID := makeUser("emp", "employee-pass", models.RoleKaryawan, models.StatusActive, a.Id, nil)
	adminID := makeUser("admin", "admin-pass", models.RoleAdminAnper, models.StatusActive, a.Id, nil)
	dupA := makeUser("duplicate", "tenant-a-pass", models.RoleKaryawan, models.StatusActive, a.Id, nil)
	dupB := makeUser("duplicate", "tenant-b-pass", models.RoleAdminAnper, models.StatusActive, b.Id, nil)
	shadow := makeUser("holding", "tenant-shadow", models.RoleKaryawan, models.StatusActive, b.Id, nil)
	makeUser("hold-off", "off-pass", models.RoleSuperAdmin, models.StatusInactive, inactive.Id, nil)
	makeUser("emp-off", "off-pass", models.RoleAdminAnper, models.StatusInactive, a.Id, nil)
	makeUser("company-off", "off-pass", models.RoleKaryawan, models.StatusActive, inactive.Id, nil)
	makeUser("ambiguous", "global-a-pass", models.RoleSuperAdmin, models.StatusActive, a.Id, nil)
	makeUser("ambiguous", "global-b-pass", models.RoleSuperAdmin, models.StatusActive, b.Id, nil)
	makeUser("same-credentials", "equal-pass", models.RoleSuperAdmin, models.StatusActive, a.Id, nil)
	collision := makeUser("same-credentials", "equal-pass", models.RoleKaryawan, models.StatusActive, b.Id, nil)

	router := gin.New()
	mustCompanyOK(t, SetupRouter(router, tx, nil))
	const missing = "Silakan pilih anak perusahaan tempat Anda terdaftar."
	const invalid = "Nomor Badge, password, atau anak perusahaan yang Anda pilih tidak sesuai."
	companyParam := func(id uint) string { return fmt.Sprintf(`,"company_id":%d`, id) }
	for i, tt := range []struct {
		name, badge, pass, companyParam string
		status                          int
		message, role, redirect         string
		userID, companyID               uint
	}{
		{"superadmin without company", "holding", "holding-pass", "", 200, "", models.RoleSuperAdmin, "/superadmin/dashboard", globalID, 0},
		{"superadmin ignores selected company", "holding", "holding-pass", companyParam(b.Id), 200, "", models.RoleSuperAdmin, "/superadmin/dashboard", globalID, 0},
		{"superadmin null company", "holding", "holding-pass", `,"company_id":null`, 200, "", models.RoleSuperAdmin, "/superadmin/dashboard", globalID, 0},
		{"superadmin wrong password without company stays stealth", "holding", "wrong-pass", "", 400, missing, "", "", 0, 0},
		{"employee", "emp", "employee-pass", companyParam(a.Id), 200, "", models.RoleKaryawan, "/portal", employeeID, a.Id},
		{"tenant admin", "admin", "admin-pass", companyParam(a.Id), 200, "", models.RoleAdminAnper, "/dashboard", adminID, a.Id},
		{"employee without company", "emp", "employee-pass", "", 400, missing, "", "", 0, 0},
		{"tenant admin zero company", "admin", "admin-pass", `,"company_id":0`, 400, missing, "", "", 0, 0},
		{"wrong company uses unified error", "emp", "employee-pass", companyParam(b.Id), 401, invalid, "", "", 0, 0},
		{"known badge incorrect password", "emp", "wrong-pass", companyParam(b.Id), 401, invalid, "", "", 0, 0},
		{"unknown badge without company requires selection", "unknown", "wrong-pass", "", 400, missing, "", "", 0, 0},
		{"unknown badge with company", "unknown", "wrong-pass", companyParam(a.Id), 401, invalid, "", "", 0, 0},
		{"duplicate resolves A", "duplicate", "tenant-a-pass", companyParam(a.Id), 200, "", models.RoleKaryawan, "/portal", dupA, a.Id},
		{"duplicate resolves B", "duplicate", "tenant-b-pass", companyParam(b.Id), 200, "", models.RoleAdminAnper, "/dashboard", dupB, b.Id},
		{"duplicate has no default tenant", "duplicate", "tenant-a-pass", "", 400, missing, "", "", 0, 0},
		{"duplicate cannot cross scopes", "duplicate", "tenant-b-pass", companyParam(a.Id), 401, invalid, "", "", 0, 0},
		{"overlapping badge stays tenant", "holding", "tenant-shadow", companyParam(b.Id), 200, "", models.RoleKaryawan, "/portal", shadow, b.Id},
		{"inactive global", "hold-off", "off-pass", "", 403, "Akun Anda tidak aktif.", "", "", 0, 0},
		{"inactive tenant account", "emp-off", "off-pass", companyParam(a.Id), 403, "Akun Anda tidak aktif.", "", "", 0, 0},
		{"inactive company", "company-off", "off-pass", companyParam(inactive.Id), 403, middleware.InactiveCompanyMessage, "", "", 0, 0},
		{"duplicate global badge fails closed", "ambiguous", "global-a-pass", "", 400, missing, "", "", 0, 0},
		{"shared credentials cannot elevate explicit tenant", "same-credentials", "equal-pass", companyParam(b.Id), 200, "", models.RoleKaryawan, "/portal", collision, b.Id},
		{"shared credentials ambiguous without selection", "same-credentials", "equal-pass", "", 400, missing, "", "", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := fmt.Sprintf(`{"badge_number":%q,"password":%q%s}`, tt.badge, tt.pass, tt.companyParam)
			req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(payload))
			req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1111", i+1) // Each case is an independent client.
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			var got struct {
				Message string
				Data    struct {
					Token      string
					RedirectTo string `json:"redirect_to"`
					User       models.User
				}
			}
			mustCompanyOK(t, json.Unmarshal(res.Body.Bytes(), &got))
			if res.Code != tt.status || tt.message != "" && !strings.HasPrefix(got.Message, tt.message) {
				t.Fatalf("status=%d want=%d; message=%q want=%q", res.Code, tt.status, got.Message, tt.message)
			}
			if tt.status != 200 {
				if got.Data.Token != "" {
					t.Fatal("failed login returned a token")
				}
				return
			}
			claims, err := middleware.ParseToken(got.Data.Token)
			mustCompanyOK(t, err)
			if claims.UserID != tt.userID || claims.BadgeNumber != tt.badge || claims.Role != tt.role || claims.CompanyID != tt.companyID ||
				got.Data.RedirectTo != tt.redirect || got.Data.User.CompanyID != tt.companyID {
				t.Fatalf("unexpected claims, profile, or redirect: %+v %q %d", claims, got.Data.RedirectTo, got.Data.User.CompanyID)
			}
			if tt.companyID == a.Id && claims.CompanyAuthVersion != a.AuthVersion {
				t.Fatal("tenant auth version missing from token")
			}
			if tt.role == models.RoleSuperAdmin {
				if claims.CompanyAuthVersion != 0 || claims.DepartmentID != nil || got.Data.User.Company != nil || got.Data.User.Department != nil {
					t.Fatal("global session inherited its legacy tenant or department")
				}
				for path, want := range map[string]int{"/api/v1/superadmin/companies": 200, "/api/v1/auth/me": 200, "/api/v1/documents": 403} {
					r := requestCompanyRoute(router, "GET", path, got.Data.Token, "", nil)
					if r.Code != want {
						t.Fatalf("%s: %d want %d %s", path, r.Code, want, r.Body)
					}
					if path == "/api/v1/auth/me" && (!strings.Contains(r.Body.String(), `"company_id":0`) || strings.Contains(r.Body.String(), `"Legacy Holding"`)) {
						t.Fatalf("unexpected /me profile %s", r.Body)
					}
				}
			}
		})
	}
}
