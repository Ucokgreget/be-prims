package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type noopTxConnector struct{}

func (noopTxConnector) Connect(context.Context) (driver.Conn, error) { return noopTxConn{}, nil }
func (noopTxConnector) Driver() driver.Driver                        { return nil }

type noopTxConn struct{}

func (noopTxConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected prepare") }
func (noopTxConn) Close() error                        { return nil }
func (noopTxConn) Begin() (driver.Tx, error)           { return noopTx{}, nil }
func (noopTxConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return noopTx{}, nil
}

type noopTx struct{}

func (noopTx) Commit() error   { return nil }
func (noopTx) Rollback() error { return nil }

func TestDeleteDocument(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name         string
		companyID    uint
		paramID      string
		queryErr     error
		deleteRows   int64
		wantStatus   int
		wantDeletes  []string
		wantQueryCnt int
	}{
		{
			name:       "invalid-company",
			companyID:  0,
			paramID:    "13",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "invalid-id",
			companyID:  7,
			paramID:    "abc",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "zero-id",
			companyID:  7,
			paramID:    "0",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:         "not-found",
			companyID:    7,
			paramID:      "13",
			queryErr:     gorm.ErrRecordNotFound,
			wantStatus:   http.StatusNotFound,
			wantQueryCnt: 1,
		},
		{
			name:         "success-tenant-isolated",
			companyID:    7,
			paramID:      "13",
			deleteRows:   1,
			wantStatus:   http.StatusOK,
			wantQueryCnt: 2,
			wantDeletes: []string{
				"document_shareds",
				"document_tags",
				"document_departments",
				"attachments",
				"documents",
			},
		},
		{
			name:         "concurrent-delete-returns-404",
			companyID:    7,
			paramID:      "13",
			deleteRows:   0,
			wantStatus:   http.StatusNotFound,
			wantQueryCnt: 2,
			wantDeletes: []string{
				"document_shareds",
				"document_tags",
				"document_departments",
				"attachments",
				"documents",
			},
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

			queryCount := 0
			var deletedTables []string

			if err := db.Callback().Query().After("gorm:query").Register("test:delete_doc_query", func(tx *gorm.DB) {
				queryCount++
				sqlStr := tx.Statement.SQL.String()
				if doc, ok := tx.Statement.Dest.(*models.Document); ok {
					hasTenant := false
					for i, v := range tx.Statement.Vars {
						if id, ok := v.(uint); ok && id == tc.companyID &&
							strings.Contains(sqlStr, fmt.Sprintf("company_id = @p%d", i+1)) {
							hasTenant = true
						}
					}
					if !hasTenant {
						t.Fatalf("document lookup missing tenant filter: %s vars=%v", sqlStr, tx.Statement.Vars)
					}
					if tc.queryErr != nil {
						tx.AddError(tc.queryErr)
						return
					}
					doc.Id = 13
					doc.CompanyID = tc.companyID
				}
				if atts, ok := tx.Statement.Dest.(*[]models.Attachment); ok {
					*atts = []models.Attachment{{Id: 1, DocumentID: 13, FilePath: "documents/tenants/7/sample.pdf"}}
				}
			}); err != nil {
				t.Fatal(err)
			}

			if err := db.Callback().Delete().After("gorm:delete").Register("test:delete_doc_exec", func(tx *gorm.DB) {
				sqlStr := tx.Statement.SQL.String()
				table := tx.Statement.Table
				if table == "document_access_logs" {
					t.Fatalf("forensic access logs must not be deleted: %s", sqlStr)
				}
				if table == "documents" {
					hasTenant := false
					for i, v := range tx.Statement.Vars {
						if id, ok := v.(uint); ok && id == tc.companyID &&
							strings.Contains(sqlStr, fmt.Sprintf("company_id = @p%d", i+1)) {
							hasTenant = true
						}
					}
					if !hasTenant {
						t.Fatalf("document delete missing tenant filter: %s vars=%v", sqlStr, tx.Statement.Vars)
					}
					tx.RowsAffected = tc.deleteRows
				} else {
					tx.RowsAffected = 1
				}
				deletedTables = append(deletedTables, table)
			}); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set(middleware.ClaimsKey, &middleware.AuthClaims{
				UserID:    2,
				Role:      models.RoleAdminAnper,
				CompanyID: tc.companyID,
			})
			c.Params = gin.Params{{Key: "id", Value: tc.paramID}}
			c.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/document/"+tc.paramID, nil)

			DeleteDocument(db)(c)

			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if queryCount != tc.wantQueryCnt {
				t.Fatalf("queryCount = %d, want %d", queryCount, tc.wantQueryCnt)
			}
			if len(deletedTables) != len(tc.wantDeletes) {
				t.Fatalf("deletedTables = %v, want %v", deletedTables, tc.wantDeletes)
			}
			for i := range tc.wantDeletes {
				if deletedTables[i] != tc.wantDeletes[i] {
					t.Fatalf("deletedTables[%d] = %q, want %q (all=%v)", i, deletedTables[i], tc.wantDeletes[i], deletedTables)
				}
			}
		})
	}
}
