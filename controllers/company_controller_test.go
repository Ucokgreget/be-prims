package controllers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestBindCompanyOptionalQuota(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, quota string
		want        int
		valid       bool
	}{
		{"omitted", "", 0, true},
		{"null", `,"storage_quota_gb":null`, 0, true},
		{"unlimited", `,"storage_quota_gb":0`, 0, true},
		{"legacy metadata", `,"storage_quota_gb":50`, 50, true},
		{"negative", `,"storage_quota_gb":-1`, 0, false},
		{"fraction", `,"storage_quota_gb":0.5`, 0, false},
		{"wrong type", `,"storage_quota_gb":"50"`, 0, false},
		{"overflow", `,"storage_quota_gb":9223372036854775808`, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{http.MethodPost, http.MethodPut} {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(method, "/companies", strings.NewReader(`{"name":"Anper","code":"A"`+tc.quota+"}"))
				company, ok := bindCompany(c)
				if ok != tc.valid || (ok && company.StorageQuotaGB != tc.want) || (!ok && rec.Code != http.StatusBadRequest) {
					t.Fatalf("%s: company=%+v valid=%v response=%d %s", method, company, ok, rec.Code, rec.Body)
				}
			}
		})
	}
}
