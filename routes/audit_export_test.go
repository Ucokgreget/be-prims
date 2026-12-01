package routes

import (
	"bytes"
	"encoding/csv"
	"mime"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"be-prims/middleware"
	"be-prims/models"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
)

const auditExportPath = "/api/v1/audit-logs/export"

func TestAuditExportGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("JWT_SECRET", "audit-export-guard-test-secret")
	router := gin.New()
	mustCompanyOK(t, SetupRouter(router, dryRunSecurityDB(t), nil))
	for _, tc := range []struct {
		role, query string
		company     uint
		want        int
	}{
		{"", "", 0, 401},
		{models.RoleKaryawan, "", 1, 403},
		{models.RoleAdminAnper, "", 0, 403},
		{models.RoleSuperAdmin, "?company_id=abc", 0, 400},
		{models.RoleSuperAdmin, "?company_id=0", 0, 400},
		{models.RoleAdminAnper, "?format=pdf", 1, 400},
		{models.RoleAdminAnper, "?action=OTHER", 1, 400},
		{models.RoleAdminAnper, "?start_date=2026-02-30", 1, 400},
		{models.RoleAdminAnper, "?start_date=2026-11-15&end_date=2026-11-01", 1, 400},
		{models.RoleAdminAnper, "?action=VIEW&action=DOWNLOAD", 1, 400},
		{models.RoleAdminAnper, "?search=%ZZ", 1, 400},
	} {
		var token string
		if tc.role != "" {
			signed, _, err := middleware.GenerateToken(middleware.AuthClaims{UserID: 1, CompanyID: tc.company, Role: tc.role})
			mustCompanyOK(t, err)
			token = signed
		}
		res := requestCompanyRoute(router, "GET", auditExportPath+tc.query, token, "", nil)
		if res.Code != tc.want || res.Header().Get("Content-Disposition") != "" {
			t.Fatalf("%s %s: got %d, want %d: %s", tc.role, tc.query, res.Code, tc.want, res.Body)
		}
	}
}

func TestAuditExportSQLServer(t *testing.T) {
	dsn := os.Getenv("PRIMS_TEST_SQLSERVER_URL")
	if dsn == "" {
		t.Skip("set PRIMS_TEST_SQLSERVER_URL to an empty, disposable SQL Server test database")
	}
	gin.SetMode(gin.TestMode)
	t.Setenv("JWT_SECRET", "audit-export-sqlserver-test-secret")
	db, err := gorm.Open(sqlserver.Open(dsn), &gorm.Config{})
	mustCompanyOK(t, err)
	pool, err := db.DB()
	mustCompanyOK(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	tx := db.Begin()
	mustCompanyOK(t, tx.Error)
	t.Cleanup(func() { mustCompanyOK(t, tx.Rollback().Error) })
	mustCompanyOK(t, tx.AutoMigrate(&models.RevokedToken{}))
	mustCompanyOK(t, tx.Exec(`
		CREATE TABLE companies (id bigint PRIMARY KEY, code nvarchar(50), status nvarchar(20), auth_version bigint);
		CREATE TABLE departments (id bigint PRIMARY KEY, company_id bigint, name nvarchar(100));
		CREATE TABLE users (id bigint PRIMARY KEY, company_id bigint, name nvarchar(100), badge_number nvarchar(50), department_id bigint);
		CREATE TABLE documents (id bigint PRIMARY KEY, company_id bigint, title nvarchar(500), document_number nvarchar(50));
		CREATE TABLE document_access_logs (id bigint PRIMARY KEY, user_id bigint, document_id bigint, action nvarchar(20), accessed_at datetimeoffset(7), ip_address nvarchar(45));
		INSERT INTO companies VALUES (7, 'SMR', 'active', 0), (8, 'PAL', 'active', 0), (9, 'INACTIVE', 'inactive', 0);
		INSERT INTO departments VALUES (10, 7, N'Produksi'), (11, 8, N'Rahasia tenant lain');
		INSERT INTO users VALUES (1, 7, N'=1+1', N'00007', 10), (2, 8, N'User luar', N'00008', 11), (3, 7, N'Siti', N'00009', 11);
		INSERT INTO documents VALUES (15, 7, REPLICATE(N'Panduan produksi, ', 12), N'SK/001'), (16, 8, N'Dokumen luar', N'SK/002');
		INSERT INTO document_access_logs VALUES
			(1, 1, 15, 'DOWNLOAD', '2026-10-31T17:00:00+00:00', '192.0.2.1'),
			(2, 3, 15, 'DOWNLOAD', '2026-11-15T16:59:59+00:00', '192.0.2.2'),
			(3, 1, 15, 'DOWNLOAD', '2026-10-31T16:59:59+00:00', '192.0.2.3'),
			(4, 1, 15, 'DOWNLOAD', '2026-11-15T17:00:00+00:00', '192.0.2.4'),
			(5, 1, 15, 'VIEW', '2026-11-12T08:00:00+00:00', '192.0.2.5'),
			(6, 2, 16, 'DOWNLOAD', '2026-11-12T08:00:00+00:00', '192.0.2.6'),
			(7, 2, 15, 'DOWNLOAD', '2026-11-12T08:00:00+00:00', '192.0.2.7'),
			(8, 1, 16, 'DOWNLOAD', '2026-11-12T08:00:00+00:00', '192.0.2.8');`).Error)

	router := gin.New()
	mustCompanyOK(t, SetupRouter(router, tx, nil))
	get := func(role string, company uint, query string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		token, _, err := middleware.GenerateToken(middleware.AuthClaims{Role: role, CompanyID: company, UserID: 1})
		mustCompanyOK(t, err)
		res := requestCompanyRoute(router, "GET", auditExportPath+query, token, "", nil)
		if res.Code != wantStatus {
			t.Fatalf("%s: got %d, want %d: %s", query, res.Code, wantStatus, res.Body)
		}
		return res
	}
	get(models.RoleAdminAnper, 9, "", 403)
	const filter = "?start_date=2026-11-01&end_date=2026-11-15&action=DOWNLOAD&company_id=8"
	assertDownload := func(res *httptest.ResponseRecorder, contentType, ext string) {
		t.Helper()
		mediaType, params, err := mime.ParseMediaType(res.Header().Get("Content-Disposition"))
		mustCompanyOK(t, err)
		date := time.Now().In(time.FixedZone("WIB", 7*3600)).Format(time.DateOnly)
		if mediaType != "attachment" || params["filename"] != "Audit_Log_SMR_"+date+ext ||
			res.Header().Get("Content-Type") != contentType || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected download headers: %v", res.Header())
		}
	}
	xlsx := get(models.RoleAdminAnper, 7, filter, 200)
	assertDownload(xlsx, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx")
	book, err := excelize.OpenReader(bytes.NewReader(xlsx.Body.Bytes()))
	mustCompanyOK(t, err)
	defer book.Close()
	const sheet = "Audit Log"
	rows, err := book.GetRows(sheet)
	mustCompanyOK(t, err)
	title := strings.Repeat("Panduan produksi, ", 12)
	want := [][]string{
		{"No.", "Waktu Kejadian (WIB)", "No. Badge", "Nama Karyawan", "Departemen / Unit Kerja", "Nomor Dokumen", "Judul Dokumen", "Tipe Aksi", "Alamat IP Pengakses"},
		{"1", "2026-11-15 23:59:59", "00009", "Siti", "", "SK/001", title, "DOWNLOAD", "192.0.2.2"},
		{"2", "2026-11-01 00:00:00", "00007", "=1+1", "Produksi", "SK/001", title, "DOWNLOAD", "192.0.2.1"},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("unexpected XLSX values: %q", rows)
	}
	formula, err := book.GetCellFormula(sheet, "D3")
	mustCompanyOK(t, err)
	styleID, err := book.GetCellStyle(sheet, "A1")
	mustCompanyOK(t, err)
	style, err := book.GetStyle(styleID)
	mustCompanyOK(t, err)
	titleWidth, err := book.GetColWidth(sheet, "G")
	mustCompanyOK(t, err)
	badgeWidth, err := book.GetColWidth(sheet, "C")
	mustCompanyOK(t, err)
	rowHeight, err := book.GetRowHeight(sheet, 2)
	mustCompanyOK(t, err)
	if formula != "" || style.Font == nil || !style.Font.Bold || !reflect.DeepEqual(style.Fill.Color, []string{"E2E8F0"}) ||
		titleWidth <= badgeWidth || rowHeight <= 18 {
		t.Fatalf("unexpected XLSX style: formula=%q header=%+v widths=%v/%v height=%v", formula, style, titleWidth, badgeWidth, rowHeight)
	}

	csvResponse := get(models.RoleSuperAdmin, 7, filter+"&format=csv", 200)
	assertDownload(csvResponse, "text/csv; charset=utf-8", ".csv")
	csvRows, err := csv.NewReader(csvResponse.Body).ReadAll()
	mustCompanyOK(t, err)
	want[2][3] = "'=1+1"
	if !reflect.DeepEqual(csvRows, want) {
		t.Fatalf("unexpected CSV values: %q", csvRows)
	}
	for search, count := range map[string]int{"00007": 2, "Panduan": 3, "Siti": 2, "Dokumen+luar": 1, "SK%2F001": 1} {
		res := get(models.RoleAdminAnper, 7, filter+"&format=csv&search="+search, 200)
		records, err := csv.NewReader(res.Body).ReadAll()
		mustCompanyOK(t, err)
		if len(records) != count {
			t.Fatalf("search=%q: got %d rows, want %d", search, len(records), count)
		}
	}
}
