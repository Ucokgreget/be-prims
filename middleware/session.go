package middleware

import (
	"errors"
	"log"
	"net/http"
	"time"

	"be-prims/models"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
)

const sessionEnded = "Sesi telah berakhir, silakan login kembali"

func RequireActiveSession(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if CheckSession(c, db, Claims(c).ID) {
			c.Next()
		}
	}
}

// CheckSession also guards the PDF endpoint, whose viewer token carries the parent session ID.
func CheckSession(c *gin.Context, db *gorm.DB, id string) bool {
	ended := func() bool {
		c.Header("Cache-Control", "no-store")
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"status": "error", "message": sessionEnded})
		return false
	}
	if id == "" {
		return ended()
	}
	if db == nil {
		sessionUnavailable(c)
		return false
	}
	var revoked int64
	if err := db.WithContext(c.Request.Context()).Model(&models.RevokedToken{}).
		Where("token_id = ? AND expires_at > ?", id, time.Now().UTC()).Count(&revoked).Error; err != nil {
		sessionUnavailable(c)
		return false
	}
	if revoked != 0 {
		return ended()
	}
	return true
}

func Logout(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		claims := Claims(c)
		conn := db.WithContext(c.Request.Context())
		err := conn.Create(&models.RevokedToken{TokenID: claims.ID, ExpiresAt: claims.ExpiresAt.Time.UTC()}).Error
		if err != nil && !errors.Is((sqlserver.Dialector{}).Translate(err), gorm.ErrDuplicatedKey) {
			sessionUnavailable(c)
			return
		}
		// ponytail: clean expired rows on logout; move to a scheduled batch job if logout volume grows.
		if err := conn.Where("expires_at <= ?", time.Now().UTC()).Delete(&models.RevokedToken{}).Error; err != nil {
			log.Print("logout: gagal membersihkan token kedaluwarsa")
		}
		c.JSON(http.StatusOK, gin.H{"status": "success", "message": "Logout berhasil."})
	}
}

func sessionUnavailable(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "Status sesi tidak dapat diperiksa"})
}
