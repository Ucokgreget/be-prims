package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"errors"
	"gorm.io/gorm"
	"slices"
	"strings"
	"testing"
)

func TestDocumentUploadSessionWithoutQuota(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  string
		version int64
		want    error
	}{
		{"active company", models.StatusActive, 7, nil},
		{"inactive company", models.StatusInactive, 7, errCompanyUploadSession},
		{"revoked session", models.StatusActive, 8, errCompanyUploadSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newViewerTestDB(t, "", false, false, "")
			var queries int
			if err := db.Callback().Query().After("gorm:query").Register("test:upload_session", func(tx *gorm.DB) {
				queries++
				sql := strings.ToLower(tx.Statement.SQL.String())
				if !strings.Contains(sql, "with (updlock, holdlock) where id = @p1") ||
					strings.Contains(sql, "storage_quota") || !slices.Equal(tx.Statement.Vars, []any{uint(11)}) {
					t.Fatalf("unexpected company session query: %s %v", sql, tx.Statement.Vars)
				}
				*tx.Statement.Dest.(*models.Company) = models.Company{Status: tc.status, AuthVersion: tc.version}
				tx.RowsAffected = 1
			}); err != nil {
				t.Fatal(err)
			}
			err := checkUploadSession(db, &middleware.AuthClaims{CompanyID: 11, CompanyAuthVersion: 7})
			if !errors.Is(err, tc.want) || queries != 1 {
				t.Fatalf("got %v, want %v; queries=%d", err, tc.want, queries)
			}
		})
	}
}
