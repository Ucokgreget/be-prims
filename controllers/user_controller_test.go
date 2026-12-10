package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	mssql "github.com/microsoft/go-mssqldb"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestCreateUserInsertResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		role string
		err  error
		want int
	}{
		{"success", models.RoleKaryawan, nil, http.StatusCreated},
		{"duplicate badge", models.RoleKaryawan, mssql.Error{Number: 2601}, http.StatusConflict},
		{"other write error", models.RoleKaryawan, errors.New("database unavailable"), http.StatusInternalServerError},
		{"reject admin anper", models.RoleAdminAnper, nil, http.StatusBadRequest},
		{"reject superadmin", models.RoleSuperAdmin, nil, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// ponytail: DryRun covers HTTP error mapping and query count, not the live unique index; verify that with SQL Server integration.
			db := newUserManagementTestDB(t)

			reads, writes := 0, 0
			if err := db.Callback().Query().After("gorm:query").Register("test:department", func(tx *gorm.DB) {
				reads++
				if dept, ok := tx.Statement.Dest.(*models.Department); ok {
					dept.Id, dept.CompanyID = 3, 2
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Callback().Create().After("gorm:create").Register("test:insert_result", func(tx *gorm.DB) {
				writes++
				tx.AddError(tc.err)
			}); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set(middleware.ClaimsKey, &middleware.AuthClaims{CompanyID: 2, Role: models.RoleAdminAnper})
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"badge_number":"B123","name":"Test User","jabatan":"Staff","id_department":3,"role":"`+tc.role+`","password":"Password123!"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			CreateUser(db)(c)

			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tc.want, w.Body)
			}
			wantCalls := 1
			if tc.want == http.StatusBadRequest {
				wantCalls = 0
			}
			if reads != wantCalls || writes != wantCalls {
				t.Fatalf("reads = %d, writes = %d; want %d each", reads, writes, wantCalls)
			}
			if tc.want == http.StatusConflict && !strings.Contains(w.Body.String(), "No. Badge tersebut sudah terdaftar") {
				t.Fatalf("missing duplicate badge message: %s", w.Body)
			}
		})
	}
}

func newUserManagementTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlserver.Open("sqlserver://localhost?database=user_test"), &gorm.Config{
		DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: logger.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func TestListUsersScopesResultsAndCountToCompanyEmployees(t *testing.T) {
	db := newUserManagementTestDB(t)
	queries := 0
	if err := db.Callback().Query().After("gorm:query").Register("test:employee_list", func(tx *gorm.DB) {
		queries++
		sql, args := tx.Statement.SQL.String(), tx.Statement.Vars
		if !strings.Contains(sql, "(company_id = @p1 AND role = @p2) AND ((LOWER(name) LIKE LOWER(@p3) OR LOWER(badge_number) LIKE LOWER(@p4)))") ||
			len(args) < 4 || args[0] != uint(2) || args[1] != models.RoleKaryawan || args[2] != "%demo%" || args[3] != "%demo%" {
			t.Fatalf("query harus membatasi pencarian ke karyawan perusahaan: %s, args=%v", sql, args)
		}
		switch dest := tx.Statement.Dest.(type) {
		case *int64:
			*dest = 1
			tx.RowsAffected = 1
		case *[]models.User:
			*dest = []models.User{{Id: 3, CompanyID: 2, Role: models.RoleKaryawan}}
		}
	}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(middleware.ClaimsKey, &middleware.AuthClaims{UserID: 1, CompanyID: 2, Role: models.RoleAdminAnper})
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/users?search=demo", nil)
	ListUsers(db)(c)
	var body struct {
		Data       []userListItem
		Pagination struct {
			Total int `json:"total_records"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || queries != 2 || len(body.Data) != 1 || body.Data[0].Role != models.RoleKaryawan || body.Pagination.Total != 1 {
		t.Fatalf("status=%d queries=%d body=%s", w.Code, queries, w.Body)
	}
}

func TestUpdateUserStatusRoleRestrictions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   string
		caller uint
		status string
		want   int
	}{
		{"admin anper", models.RoleAdminAnper, 1, models.StatusInactive, http.StatusForbidden},
		{"superadmin", models.RoleSuperAdmin, 1, models.StatusActive, http.StatusForbidden},
		{"own admin account", models.RoleAdminAnper, 5, models.StatusInactive, http.StatusForbidden},
		{"self guard", models.RoleKaryawan, 5, models.StatusInactive, http.StatusBadRequest},
		{"employee deactivate", models.RoleKaryawan, 1, models.StatusInactive, http.StatusOK},
		{"employee reactivate", models.RoleKaryawan, 1, models.StatusActive, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newUserManagementTestDB(t)
			if err := db.Callback().Query().After("gorm:query").Register("test:status_target", func(tx *gorm.DB) {
				*tx.Statement.Dest.(*models.User) = models.User{Id: 5, CompanyID: 2, Role: tc.role}
			}); err != nil {
				t.Fatal(err)
			}
			writes := 0
			if err := db.Callback().Update().After("gorm:update").Register("test:status_write", func(tx *gorm.DB) {
				writes++
			}); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set(middleware.ClaimsKey, &middleware.AuthClaims{UserID: tc.caller, CompanyID: 2, Role: models.RoleAdminAnper})
			c.Params = gin.Params{{Key: "id", Value: "5"}}
			c.Request = httptest.NewRequest(http.MethodPatch, "/api/v1/users/5/status", strings.NewReader(`{"status":"`+tc.status+`"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			UpdateUserStatus(db)(c)
			wantWrites := 0
			if tc.want == http.StatusOK {
				wantWrites = 1
			}
			if w.Code != tc.want || writes != wantWrites {
				t.Fatalf("status=%d writes=%d; want %d and %d; body=%s", w.Code, writes, tc.want, wantWrites, w.Body)
			}
		})
	}
}
