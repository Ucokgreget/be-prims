package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/minio/madmin-go/v3"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
)

func TestGetDashboardStatisticStorage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var adminCalls atomic.Int32
	minio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		adminCalls.Add(1)
		if r.URL.Path != "/minio/admin/v3/storageinfo" {
			t.Errorf("unexpected admin request: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(madmin.StorageInfo{Disks: []madmin.Disk{
			{State: "ok", TotalSpace: 100 << 30, UsedSpace: 12 << 30, AvailableSpace: 88 << 30},
		}})
	}))
	defer minio.Close()
	t.Setenv("MINIO_ENDPOINT", strings.TrimPrefix(minio.URL, "http://"))
	t.Setenv("MINIO_ACCESS_KEY", "test-access")
	t.Setenv("MINIO_SECRET_KEY", "test-secret")
	t.Setenv("MINIO_USE_SSL", "false")
	db, err := gorm.Open(sqlserver.Open("sqlserver://localhost?database=dashboard_test"), &gorm.Config{
		DryRun: true, DisableAutomaticPing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	var queries []string
	if err := db.Callback().Query().After("gorm:query").Register("test:dashboard", func(tx *gorm.DB) {
		sql := strings.ToLower(strings.NewReplacer(`"`, "", "[", "", "]", "").Replace(tx.Statement.SQL.String()))
		queries = append(queries, sql)
		switch dest := tx.Statement.Dest.(type) {
		case *int64:
			switch {
			case strings.Contains(sql, "from companies where status"):
				if len(tx.Statement.Vars) != 1 || tx.Statement.Vars[0] != "active" {
					t.Fatalf("unexpected company count filter: %v", tx.Statement.Vars)
				}
				*dest = 1
				tx.RowsAffected = 1
			case strings.Contains(sql, "from users where status"):
				if len(tx.Statement.Vars) != 1 || tx.Statement.Vars[0] != "active" {
					t.Fatalf("unexpected user count filter: %v", tx.Statement.Vars)
				}
				*dest = 9
				tx.RowsAffected = 1
			case strings.Contains(sql, "sum(cast(file_size as bigint))"):
				*dest = 3_000_000_513
			}
		case *[]dashboardCompanyStorage:
			*dest = []dashboardCompanyStorage{
				{ID: 1, Name: "Anper A", Code: "A", StorageQuotaGB: 50, UsedBytes: 3_000_000_000, TotalDocuments: 2},
				{ID: 2, Name: "Anper B", Code: "B", UsedBytes: 513, TotalDocuments: 1},
				{ID: 3, Name: "Anper C", Code: "C"},
			}
		}
	}); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/dashboard", GetDashboardStatistic(db))
	for range 2 {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
		var body struct {
			Data struct {
				TotalCompanies int64 `json:"total_companies"`
				TotalUsers     int64 `json:"total_users"`
				StorageUsage   struct {
					UsedBytes          int64   `json:"used_bytes"`
					DocumentsUsedBytes int64   `json:"documents_used_bytes"`
					ServerTotalBytes   int64   `json:"server_total_bytes"`
					ServerUsedBytes    int64   `json:"server_used_bytes"`
					ServerFreeBytes    int64   `json:"server_free_bytes"`
					UsagePercent       float64 `json:"usage_percent"`
					MinIOStatus        string  `json:"minio_status"`
				} `json:"storage_usage"`
				CompaniesStorage []dashboardCompanyStorage `json:"companies_storage"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s, decode error = %v", rec.Code, rec.Body, err)
		}
		data := body.Data
		usage := data.StorageUsage
		if data.TotalCompanies != 1 || data.TotalUsers != 9 || usage.DocumentsUsedBytes != 3_000_000_513 || usage.UsedBytes != usage.DocumentsUsedBytes ||
			usage.ServerTotalBytes != 100<<30 || usage.ServerUsedBytes != 12<<30 || usage.ServerFreeBytes != 88<<30 ||
			usage.UsagePercent != 12 || usage.MinIOStatus != "available" || len(data.CompaniesStorage) != 3 ||
			data.CompaniesStorage[0].UsedBytes != 3_000_000_000 || data.CompaniesStorage[0].TotalDocuments != 2 ||
			data.CompaniesStorage[1].UsedBytes != 513 || data.CompaniesStorage[1].TotalDocuments != 1 ||
			data.CompaniesStorage[2].UsedBytes != 0 || data.CompaniesStorage[2].TotalDocuments != 0 {
			t.Fatalf("unexpected dashboard response: %s", rec.Body)
		}
		if len(queries) != 5 ||
			queries[3] != "select coalesce(sum(cast(file_size as bigint)), 0) from attachments" ||
			!strings.Contains(queries[4], "count(distinct d.id) as total_documents") ||
			!strings.Contains(queries[4], "coalesce(sum(cast(a.file_size as bigint)), 0) as used_bytes from companies as c left join documents as d on d.company_id = c.id left join attachments as a on a.document_id = d.id group by c.id, c.name, c.code, c.storage_quota_gb") {
			t.Fatalf("unexpected dashboard queries: %v", queries)
		}
		queries = nil
	}
	if adminCalls.Load() != 1 {
		t.Fatalf("dashboard did not cache admin data: %d requests", adminCalls.Load())
	}
}
