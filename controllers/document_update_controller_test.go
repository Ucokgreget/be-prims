package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestUpdateDocumentTags(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name           string
		body           string
		tagCount       int64
		wantStatus     int
		wantDeletedTag bool
		wantCreatedTag int
	}{
		{
			name:           "replace-tags",
			body:           `{"tag_id":[1,4,4]}`,
			tagCount:       2,
			wantStatus:     http.StatusOK,
			wantDeletedTag: true,
			wantCreatedTag: 2,
		},
		{
			name:           "clear-tags",
			body:           `{"tag_id":[]}`,
			tagCount:       0,
			wantStatus:     http.StatusOK,
			wantDeletedTag: true,
			wantCreatedTag: 0,
		},
		{
			name:           "invalid-tag-id",
			body:           `{"tag_id":[1,999]}`,
			tagCount:       1,
			wantStatus:     http.StatusBadRequest,
			wantDeletedTag: false,
			wantCreatedTag: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB := sql.OpenDB(noopTxConnector{})
			t.Cleanup(func() { _ = sqlDB.Close() })

			db, err := gorm.Open(sqlserver.New(sqlserver.Config{Conn: sqlDB}), &gorm.Config{
				DryRun:                 true,
				DisableAutomaticPing:   true,
				SkipDefaultTransaction: true,
				Logger:                 logger.Discard,
			})
			if err != nil {
				t.Fatal(err)
			}

			deletedTag := false
			createdTagCount := 0

			if err := db.Callback().Query().After("gorm:query").Register("test:update_tag_query", func(tx *gorm.DB) {
				if doc, ok := tx.Statement.Dest.(*models.Document); ok {
					doc.Id = 14
					doc.CompanyID = 1
					doc.UUID = "doc-14"
				}
				if cnt, ok := tx.Statement.Dest.(*int64); ok && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "tags") {
					*cnt = tc.tagCount
					tx.RowsAffected = 1
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Callback().Delete().After("gorm:delete").Register("test:update_tag_delete", func(tx *gorm.DB) {
				if tx.Statement.Table == "document_tags" {
					deletedTag = true
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Callback().Create().After("gorm:create").Register("test:update_tag_create", func(tx *gorm.DB) {
				if rows, ok := tx.Statement.Dest.(*[]models.DocumentTag); ok {
					createdTagCount = len(*rows)
				}
			}); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set(middleware.ClaimsKey, &middleware.AuthClaims{
				UserID:    2,
				Role:      models.RoleAdminAnper,
				CompanyID: 1,
			})
			c.Params = gin.Params{{Key: "id", Value: "14"}}
			c.Request = httptest.NewRequest(http.MethodPatch, "/api/v1/document/14", strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")

			UpdateDocument(db)(c)

			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if deletedTag != tc.wantDeletedTag {
				t.Fatalf("deletedTag = %v, want %v", deletedTag, tc.wantDeletedTag)
			}
			if createdTagCount != tc.wantCreatedTag {
				t.Fatalf("createdTagCount = %d, want %d", createdTagCount, tc.wantCreatedTag)
			}
		})
	}
}

func TestUpdateDocumentReplacementSessionWithoutQuota(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, oldSize := range []int64{0, 9, 3 << 30} {
		for _, tc := range []struct {
			name, status string
			version      int64
			allowed      bool
		}{
			{"active", models.StatusActive, 7, true},
			{"inactive", models.StatusInactive, 7, false},
			{"revoked", models.StatusActive, 8, false},
		} {
			t.Run(fmt.Sprintf("%s/old-bytes-%d", tc.name, oldSize), func(t *testing.T) {
				sqlDB := sql.OpenDB(noopTxConnector{})
				t.Cleanup(func() { _ = sqlDB.Close() })
				db, err := gorm.Open(sqlserver.New(sqlserver.Config{Conn: sqlDB}), &gorm.Config{
					DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: logger.Discard,
				})
				if err != nil {
					t.Fatal(err)
				}
				companyReads := 0
				if err := db.Callback().Query().After("gorm:query").Register("test:replacement_session", func(tx *gorm.DB) {
					switch dest := tx.Statement.Dest.(type) {
					case *models.Document:
						*dest = models.Document{Id: 14, CompanyID: 1, UUID: "doc-14", Attachment: models.Attachment{Id: 2, FileSize: oldSize}}
					case *models.Company:
						companyReads++
						query := strings.ToLower(tx.Statement.SQL.String())
						if strings.Contains(query, "storage_quota") || !strings.Contains(query, "with (updlock, holdlock)") {
							t.Fatalf("expected locked session check without quota: %s", query)
						}
						*dest = models.Company{Status: tc.status, AuthVersion: tc.version, StorageQuotaGB: 1}
					}
					tx.RowsAffected = 1
				}); err != nil {
					t.Fatal(err)
				}
				updated := false
				// Stop before object upload: this check tests the shared session guard, not S3.
				if err := db.Callback().Update().Before("gorm:update").Register("test:stop_before_upload", func(tx *gorm.DB) {
					updated = true
					tx.AddError(errors.New("test: stop before object upload"))
				}); err != nil {
					t.Fatal(err)
				}
				var body bytes.Buffer
				writer := multipart.NewWriter(&body)
				part, err := writer.CreateFormFile("attachment", "qa.pdf")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write([]byte("%PDF-1.0\n")); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Set(middleware.ClaimsKey, &middleware.AuthClaims{UserID: 2, CompanyID: 1, CompanyAuthVersion: 7})
				c.Params = gin.Params{{Key: "id", Value: "14"}}
				c.Request = httptest.NewRequest(http.MethodPatch, "/api/v1/document/14", &body)
				c.Request.Header.Set("Content-Type", writer.FormDataContentType())
				UpdateDocument(db)(c)
				wantStatus := http.StatusForbidden
				if tc.allowed {
					wantStatus = http.StatusInternalServerError
				}
				if companyReads != 1 || updated != tc.allowed || w.Code != wantStatus {
					t.Fatalf("session reads=%d updated=%v status=%d body=%s", companyReads, updated, w.Code, w.Body)
				}
			})
		}
	}
}
