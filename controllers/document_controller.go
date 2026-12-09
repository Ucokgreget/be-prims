package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"be-prims/request"
	"be-prims/storage"
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func GetAllDocumentByCompany(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)

		var document []models.Document

		if err := db.
			Preload("Attachment").
			Preload("Category").
			Preload("Tags", func(tx *gorm.DB) *gorm.DB { return tx.Preload("Tag") }).
			Preload("Departments", func(tx *gorm.DB) *gorm.DB { return tx.Preload("Department") }).
			Where("company_id = ?", claims.CompanyID).
			Find(&document).Error; err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Ada yang salah",
			})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status": "success",
			"data":   document,
		})

	}
}

func GetDocumentByIdByCompany(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)
		id := c.Param("id")

		var document models.Document

		if err := db.
			Preload("Attachment").
			Preload("Category").
			Preload("Tags", func(tx *gorm.DB) *gorm.DB { return tx.Preload("Tag") }).
			Preload("Departments", func(tx *gorm.DB) *gorm.DB { return tx.Preload("Department") }).
			Where("id = ? AND company_id = ?", id, claims.CompanyID).
			Find(&document).Error; err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Ada yang salah",
			})
			return
		}

		if document.Id == 0 {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
				"status":  "error",
				"message": "Dokumen tidak ditemukan",
			})
			return
		}

		detailResp, err := buildDocumentDetailResponse(db, document)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Gagal memuat penerima akses dokumen",
			})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status": "success",
			"data":   detailResp,
		})

	}
}

var errCompanyUploadSession = errors.New("company upload session revoked")

func checkUploadSession(tx *gorm.DB, claims *middleware.AuthClaims) error {
	// Keep the company lock until commit so deactivation cannot race an upload.
	var company models.Company
	if err := tx.Raw(`SELECT status, auth_version
		FROM companies WITH (UPDLOCK, HOLDLOCK) WHERE id = ?`, claims.CompanyID).Take(&company).Error; err != nil {
		return err
	}
	if company.Status != models.StatusActive || company.AuthVersion != claims.CompanyAuthVersion {
		return errCompanyUploadSession
	}
	return nil
}

func CreateDocument(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)

		input, ok := bindDocumentUpload(c)
		if form := c.Request.MultipartForm; form != nil {
			defer form.RemoveAll()
		}
		if !ok {
			return
		}

		if len(input.SharedTo) > 0 {
			var count int64
			if err := db.Model(&models.User{}).
				Where("id IN ? AND company_id = ?", input.SharedTo, claims.CompanyID).
				Count(&count).Error; err != nil {
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
					"status":  "error",
					"message": "Gagal memeriksa pengguna",
				})
				return
			}
			if count != int64(len(input.SharedTo)) {
				documentUploadError(c, http.StatusBadRequest, "invalid_fields", "Penerima akses tidak valid.",
					gin.H{"shared_to": "Gunakan ID pengguna yang berbeda dan terdaftar di perusahaan Anda."})
				return
			}

		}

		now := time.Now()

		document := models.Document{
			UUID:            uuid.New().String(),
			Title:           html.EscapeString(input.Title),
			Description:     html.EscapeString(input.Description),
			DocumentNumber:  input.DocumentNumber,
			PublicationDate: input.PublicationDate,
			IsPrivate:       input.IsPrivate,
			AllowDownload:   input.AllowDownload,
			Status:          models.StatusActive,
			CategoryID:      input.CategoryID,
			CompanyID:       claims.CompanyID,
			CreatedBy:       claims.UserID,
			CreatedAt:       now,
		}

		objectKey := storage.TenantPrefix(claims.CompanyID) + document.UUID + ".pdf"
		var uploadErr error
		ctx := c.Request.Context()
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := checkUploadSession(tx, claims); err != nil {
				return err
			}
			if err := tx.Create(&document).Error; err != nil {
				return err
			}

			depts := make([]models.DocumentDepartment, len(input.DepartmentID))
			for i, id := range input.DepartmentID {
				depts[i] = models.DocumentDepartment{DocumentID: document.Id, DepartmentID: id}
			}

			tags := make([]models.DocumentTag, len(input.TagID))
			for i, id := range input.TagID {
				tags[i] = models.DocumentTag{DocumentID: document.Id, TagID: id}
			}

			if len(depts) > 0 {
				if err := tx.Create(&depts).Error; err != nil {
					return err
				}
			}

			if len(tags) > 0 {
				if err := tx.Create(&tags).Error; err != nil {
					return err
				}
			}

			attachment := models.Attachment{
				DocumentID: document.Id,
				FileName:   input.Attachments.Filename,
				FilePath:   "/uploads/" + objectKey,
				FileSize:   input.Attachments.Size,
				CreatedAt:  now,
			}

			if err := tx.Create(&attachment).Error; err != nil {
				return err
			}

			if len(input.SharedTo) > 0 {
				sharedTo := make([]models.DocumentShared, len(input.SharedTo))
				for i, id := range input.SharedTo {
					sharedTo[i] = models.DocumentShared{DocumentID: document.Id, UserID: id, SharedBy: claims.UserID}
				}
				if err := tx.Create(&sharedTo).Error; err != nil {
					return err
				}
			}

			uploadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			uploadErr = storage.Upload(uploadCtx, objectKey, input.Attachments)
			return uploadErr
		})
		if err != nil {
			switch {
			case errors.Is(err, errCompanyUploadSession):
				documentUploadError(c, http.StatusUnauthorized, "session_revoked", "Sesi tidak berlaku. Silakan login kembali.", nil)
			case uploadErr != nil:
				// The transaction did not attempt COMMIT. An ambiguous PUT can be cleaned up safely.
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				storage.Delete(cleanupCtx, []string{objectKey})
				documentUploadError(c, http.StatusInternalServerError, "upload_failed", "Gagal mengunggah file", nil)
			default:
				// Do not delete an uploaded object if the outcome of COMMIT is unknown.
				log.Printf("document: gagal menyimpan %s: %v", document.UUID, err)
				documentUploadError(c, http.StatusInternalServerError, "save_failed", "Gagal menyimpan dokumen", nil)
			}
			return
		}

		c.JSON(http.StatusCreated, gin.H{
			"status":  "success",
			"message": "Data dokumen berhasil dibuat",
			"data":    document,
		})
	}
}

func DeleteDocument(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)
		if claims == nil || claims.CompanyID == 0 {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"status":  "error",
				"message": "Perusahaan tidak valid.",
			})
			return
		}

		docID, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || docID == 0 {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "ID dokumen tidak valid.",
			})
			return
		}

		ctx := c.Request.Context()
		var doc models.Document
		if err := db.WithContext(ctx).
			Where("id = ? AND company_id = ?", uint(docID), claims.CompanyID).
			First(&doc).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
					"status":  "error",
					"message": "Dokumen tidak ditemukan.",
				})
				return
			}
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Gagal memuat dokumen.",
			})
			return
		}

		var attachments []models.Attachment
		if err := db.WithContext(ctx).Where("document_id = ?", doc.Id).Find(&attachments).Error; err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Gagal memuat lampiran dokumen.",
			})
			return
		}

		err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("document_id = ?", doc.Id).Delete(&models.DocumentShared{}).Error; err != nil {
				return err
			}
			if err := tx.Where("document_id = ?", doc.Id).Delete(&models.DocumentTag{}).Error; err != nil {
				return err
			}
			if err := tx.Where("document_id = ?", doc.Id).Delete(&models.DocumentDepartment{}).Error; err != nil {
				return err
			}
			if err := tx.Where("document_id = ?", doc.Id).Delete(&models.Attachment{}).Error; err != nil {
				return err
			}
			res := tx.Where("id = ? AND company_id = ?", doc.Id, claims.CompanyID).Delete(&models.Document{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
					"status":  "error",
					"message": "Dokumen tidak ditemukan.",
				})
				return
			}
			log.Printf("document: gagal menghapus id=%d company=%d: %v", doc.Id, claims.CompanyID, err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Gagal menghapus dokumen.",
			})
			return
		}

		objectKeys := make([]string, 0, len(attachments))
		for _, att := range attachments {
			if key := strings.TrimSpace(storage.ObjectKeyFromFileUrl(att.FilePath)); key != "" {
				objectKeys = append(objectKeys, key)
			}
		}
		if len(objectKeys) > 0 {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			storage.Delete(cleanupCtx, objectKeys)
			cancel()
		}

		c.JSON(http.StatusOK, gin.H{
			"status":  "success",
			"message": "Dokumen berhasil dihapus.",
		})
	}
}

// UpdateDocumentStatus menonaktifkan atau mengaktifkan kembali dokumen milik
// perusahaan Admin Anper tanpa menghapus data file maupun riwayat audit trail.
func UpdateDocumentStatus(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)
		if claims == nil || claims.CompanyID == 0 {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"status":  "error",
				"message": "Perusahaan tidak valid.",
			})
			return
		}

		docID, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || docID == 0 {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "ID dokumen tidak valid.",
			})
			return
		}

		var input request.UpdateUserStatusRequest
		if err := c.ShouldBindJSON(&input); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Status harus active atau inactive.",
			})
			return
		}

		now := time.Now().UTC()
		updatedBy := claims.UserID
		err = db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
			res := tx.Model(&models.Document{}).
				Where("id = ? AND company_id = ?", uint(docID), claims.CompanyID).
				Updates(map[string]any{
					"status":     input.Status,
					"updated_by": &updatedBy,
					"updated_at": &now,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			verb := "mengaktifkan kembali"
			if input.Status == models.StatusInactive {
				verb = "menonaktifkan"
			}
			return tx.Create(&models.AuditLog{
				ActorID: claims.UserID,
				Message: fmt.Sprintf("Admin Anper %s dokumen ID %d", verb, docID),
			}).Error
		})
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
				"status":  "error",
				"message": "Dokumen tidak ditemukan.",
			})
		case err != nil:
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Gagal memperbarui status dokumen.",
			})
		default:
			msg := "Dokumen berhasil diaktifkan kembali."
			if input.Status == models.StatusInactive {
				msg = "Dokumen berhasil dinonaktifkan."
			}
			c.JSON(http.StatusOK, gin.H{
				"status":  "success",
				"message": msg,
				"data": gin.H{
					"id":     uint(docID),
					"status": input.Status,
				},
			})
		}
	}
}
