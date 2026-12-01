package routes

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"testing"

	"be-prims/middleware"
	"be-prims/models"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
)

const catalogURL = "/api/v1/documents"
const adminDocumentsURL = "/api/v1/admin/documents"

func TestDocumentCatalogAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("JWT_SECRET", "catalog-auth-test-secret")
	router := gin.New()
	mustCompanyOK(t, SetupRouter(router, dryRunSecurityDB(t), nil))
	for _, path := range []string{catalogURL, adminDocumentsURL, "/api/v1/portal/departments", "/api/v1/portal/tags"} {
		if rec := requestCompanyRoute(router, http.MethodGet, path, "", "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a token: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := requestCompanyRoute(router, http.MethodDelete, "/api/v1/document/13", "", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("DELETE /api/v1/document/13 without a token: %d %s", rec.Code, rec.Body)
	}
	token, _, err := middleware.GenerateToken(middleware.AuthClaims{Role: models.RoleKaryawan, CompanyID: 7})
	mustCompanyOK(t, err)
	if rec := requestCompanyRoute(router, http.MethodGet, adminDocumentsURL, token, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("employee at admin endpoint: %d %s", rec.Code, rec.Body)
	}
	if rec := requestCompanyRoute(router, http.MethodDelete, "/api/v1/document/13", token, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("employee at delete document endpoint: %d %s", rec.Code, rec.Body)
	}
}

func TestDocumentCatalogSQLServer(t *testing.T) {
	dsn := os.Getenv("PRIMS_TEST_SQLSERVER_URL")
	if dsn == "" {
		t.Skip("set PRIMS_TEST_SQLSERVER_URL to an empty, disposable SQL Server test database")
	}
	gin.SetMode(gin.TestMode)
	t.Setenv("JWT_SECRET", "catalog-integration-test-secret")
	db, err := gorm.Open(sqlserver.Open(dsn), &gorm.Config{})
	mustCompanyOK(t, err)
	sqlDB, err := db.DB()
	mustCompanyOK(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	tx := db.Begin()
	mustCompanyOK(t, tx.Error)
	t.Cleanup(func() { mustCompanyOK(t, tx.Rollback().Error) })
	mustCompanyOK(t, tx.AutoMigrate(&models.RevokedToken{}))
	mustCompanyOK(t, tx.Exec(`
		CREATE TABLE companies (id bigint PRIMARY KEY, status nvarchar(20), auth_version bigint);
		CREATE TABLE categories (id bigint PRIMARY KEY, company_id bigint, level bigint NULL, name nvarchar(100), status nvarchar(20));
		CREATE TABLE departments (id bigint PRIMARY KEY, company_id bigint, name nvarchar(100));
		CREATE TABLE document_departments (document_id bigint, department_id bigint);
		CREATE TABLE documents (id bigint PRIMARY KEY, company_id bigint, category_id bigint, uuid nvarchar(50), created_by bigint,
			title nvarchar(100) COLLATE Latin1_General_100_CS_AS, document_number nvarchar(50) COLLATE Latin1_General_100_CS_AS,
			publication_date datetimeoffset(7), created_at datetimeoffset(7) DEFAULT '2026-11-01', is_private bit, allow_download bit);
		CREATE TABLE users (id bigint PRIMARY KEY, name nvarchar(100));
		CREATE TABLE document_access_logs (document_id bigint, user_id bigint, action nvarchar(20));

		INSERT INTO companies VALUES (7, 'active', 0), (8, 'active', 0), (9, 'inactive', 0);
		INSERT INTO categories VALUES (10, 7, 2, 'SOP', 'active'), (11, 7, NULL, 'Keputusan Direksi', 'active'),
			(12, 8, 2, 'SOP Anper B', 'active'), (13, 7, 3, 'Kategori nonaktif', 'inactive');
		INSERT INTO departments VALUES (1, 7, 'Arsip'), (2, 7, 'Produksi'), (3, 8, 'Produksi Anper B');
		INSERT INTO document_departments VALUES (1, 1), (1, 2), (1, 2), (1, 3), (2, 2), (3, 1), (5, 2), (6, 3), (8, 3);
		INSERT INTO users VALUES (1, 'Admin A');
		INSERT INTO documents (id, company_id, category_id, uuid, created_by, title, document_number, publication_date, is_private, allow_download) VALUES
			(1, 7, 10, 'doc-1', 1, 'SOP Granulasi', 'SOP/001', '2026-10-31T23:59:59.9999999-05:00', 0, 0),
			(2, 7, 10, 'doc-2', 1, 'Instruksi', 'SOP/%_~/[UPPER]', '2026-10-01T00:00:00+07:00', 0, 1),
			(3, 7, 10, 'doc-3', 1, 'SOP Granulasi', 'SOP/003', '2026-11-01', 0, 0),
			(4, 7, 11, 'doc-4', 1, 'Keputusan Direksi', 'SK/001', '2026-10-15', 0, 1),
			(5, 7, 10, 'doc-5', 1, 'SOP Granulasi', 'SOP/005', '2026-10-15', 1, 0),
			(6, 8, 12, 'doc-6', 1, 'SOP Granulasi', 'SOP/006', '2026-10-15', 0, 0),
			(7, 7, 12, 'doc-7', 1, 'Kategori salah tenant', 'SOP/007', '2026-10-15', 0, 0),
			(8, 7, 10, 'doc-8', 1, 'Unit salah tenant', 'SOP/008', '2026-10-15', 0, 0),
			(9, 7, 13, 'doc-9', 1, 'Dokumen publik kategori nonaktif', 'IK/009', '2026-10-15', 0, 0);
	`).Error)

	router := gin.New()
	mustCompanyOK(t, SetupRouter(router, tx, nil))
	token := func(role string, company uint) string {
		t.Helper()
		signed, _, err := middleware.GenerateToken(middleware.AuthClaims{Role: role, CompanyID: company, UserID: 1})
		mustCompanyOK(t, err)
		return signed
	}
	employee := token(models.RoleKaryawan, 7)
	admin := token(models.RoleAdminAnper, 7)
	call := func(path, token string, want int) []byte {
		t.Helper()
		rec := requestCompanyRoute(router, http.MethodGet, path, token, "", nil)
		if rec.Code != want {
			t.Fatalf("%s: %d, want %d: %s", path, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}
	call(catalogURL, token(models.RoleKaryawan, 9), http.StatusForbidden)
	for _, query := range []string{"?hierarchy_level=LEVEL_6", "?id_department=0", "?id_category=abc", "?start_date=2026-02-30",
		"?start_date=2026-10-2", "?start_date=2026-11-01&end_date=2026-10-31", "?allow_download=1", "?limit=101", "?page=0",
		"?page=2147483650", "?id_category=10&id_category=12", "?search=%ZZ"} {
		call(catalogURL+query, employee, http.StatusBadRequest)
	}

	type document struct {
		ID              uint
		HierarchyLevel  string  `json:"hierarchy_level"`
		DepartmentName  *string `json:"department_name"`
		PublicationDate string  `json:"publication_date"`
		AllowDownload   bool    `json:"allow_download"`
		CategoryName    string  `json:"category_name"`
		DocumentNumber  string  `json:"document_number"`
		Title           string
	}
	catalog := func(token, query string, page, limit, total, pages int, ids ...uint) []document {
		t.Helper()
		body := call(catalogURL+query, token, http.StatusOK)
		var result struct {
			Success    bool
			Data       []document
			Pagination map[string]int
		}
		mustCompanyOK(t, json.Unmarshal(body, &result))
		want := map[string]int{"page": page, "limit": limit, "total_records": total, "total_pages": pages}
		if !result.Success || result.Data == nil || !reflect.DeepEqual(result.Pagination, want) || len(result.Data) != len(ids) {
			t.Fatalf("%s: %s", query, body)
		}
		for i, id := range ids {
			if result.Data[i].ID != id {
				t.Fatalf("%s: want IDs %v: %s", query, ids, body)
			}
		}
		return result.Data
	}
	combined := "?search=GRANULASI&hierarchy_level=LEVEL_2&id_category=10&id_department=2&start_date=2026-10-01&" +
		"end_date=2026-10-31&allow_download=false&company_id=8&is_private=true"
	got := catalog(employee, combined, 1, 10, 1, 1, 1)[0]
	if got.DepartmentName == nil || *got.DepartmentName != "Arsip, Produksi" || got.HierarchyLevel != "LEVEL_2" || got.AllowDownload ||
		got.PublicationDate != "2026-10-31" || got.CategoryName != "SOP" || got.DocumentNumber != "SOP/001" || got.Title != "SOP Granulasi" {
		t.Fatalf("incorrect catalog metadata: %+v", got)
	}
	catalog(admin, combined, 1, 10, 1, 1, 1)
	catalog(token(models.RoleKaryawan, 8), "?search=granulasi&company_id=7", 1, 10, 1, 1, 6)
	catalog(employee, "?search=%25_~%2F%5Bupper%5D&start_date=2026-10-01&end_date=2026-10-01&allow_download=true", 1, 10, 1, 1, 2)
	catalog(employee, "?id_department=3", 1, 10, 0, 0)
	catalog(employee, "?page=2&limit=2", 2, 2, 6, 3, 4, 3)
	catalog(employee, "?page=4&limit=2", 4, 2, 6, 3)
	all := catalog(employee, "", 1, 10, 6, 1, 9, 8, 4, 3, 2, 1)
	if all[1].DepartmentName != nil || all[5].DepartmentName == nil || *all[5].DepartmentName != "Arsip, Produksi" {
		t.Fatalf("incorrect default department names: %+v", all)
	}
	sk := catalog(employee, "?hierarchy_level=SK_DIREKSI", 1, 10, 1, 1, 4)[0]
	if sk.HierarchyLevel != "SK_DIREKSI" || sk.DepartmentName != nil {
		t.Fatalf("incorrect SK Direksi metadata: %+v", sk)
	}

	var departments struct{ Data []struct{ ID uint } }
	mustCompanyOK(t, json.Unmarshal(call("/api/v1/portal/departments", employee, http.StatusOK), &departments))
	if len(departments.Data) != 2 || departments.Data[0].ID != 1 || departments.Data[1].ID != 2 {
		t.Fatalf("incorrect tenant departments: %+v", departments)
	}
	var adminList struct {
		Status string
		Data   []struct {
			ID        uint
			IsPrivate bool `json:"is_private"`
		}
	}
	mustCompanyOK(t, json.Unmarshal(call(adminDocumentsURL+"?mode=private", admin, http.StatusOK), &adminList))
	if adminList.Status != "success" || len(adminList.Data) != 1 || adminList.Data[0].ID != 5 || !adminList.Data[0].IsPrivate {
		t.Fatalf("incorrect admin list after route migration: %+v", adminList)
	}
}
