package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"be-prims/request"
	"math"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var validate = validator.New()

const (
	invalidCredentialMsg = "Nomor Badge atau password salah."
	selectCompanyMsg     = "Silakan pilih anak perusahaan tempat Anda terdaftar."
	wrongCompanyMsg      = "Nomor Badge Anda tidak terdaftar di anak perusahaan yang dipilih."
	// Valid cost-10 hash used only to perform comparable work when no account can match.
	dummyLoginHash = "$2y$10$eW/czuEAgN4/sR8m4jnvBuEBcZRDnq1r6kkZBMrDoAi5Lu391dnH6"
)

func Login(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
		var input request.LoginRequest
		if err := c.ShouldBindJSON(&input); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Nomor Badge dan password wajib diisi.",
			})
			return
		}

		if err := validate.Struct(&input); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": err.Error(),
			})
			return
		}

		if len(input.Password) > 72 || utf16Length(input.BadgeNumber) > 50 {
			loginError(c, http.StatusUnauthorized, invalidCredentialMsg)
			return
		}
		var companyID uint
		if input.CompanyID != nil {
			companyID = *input.CompanyID
		}
		tenant, global, err := loginCandidates(db.WithContext(c.Request.Context()), input.BadgeNumber, companyID)
		if err != nil {
			internalError(c)
			return
		}
		password := []byte(input.Password)
		tenantOK, globalOK := loginPasswordMatches(tenant, password), loginPasswordMatches(global, password)
		var user *models.User
		switch {
		case tenantOK && companyID != 0 && tenant.CompanyID == companyID:
			user = tenant
		case globalOK && !tenantOK:
			user = global
		case tenantOK && !globalOK && companyID == 0:
			loginError(c, http.StatusBadRequest, selectCompanyMsg)
			return
		case tenantOK && !globalOK:
			loginError(c, http.StatusUnauthorized, wrongCompanyMsg)
			return
		default:
			loginError(c, http.StatusUnauthorized, invalidCredentialMsg)
			return
		}
		if user.Status != models.StatusActive {
			loginError(c, http.StatusForbidden, "Akun Anda tidak aktif. Silakan hubungi administrator.")
			return
		}
		var companyVersion int64
		redirectTo := "/portal"
		if user.Role != models.RoleSuperAdmin {
			if user.Company == nil || user.Company.Status != models.StatusActive {
				loginError(c, http.StatusForbidden, middleware.InactiveCompanyMessage)
				return
			}
			companyVersion = user.Company.AuthVersion
			if user.Role == models.RoleAdminAnper {
				redirectTo = "/dashboard"
			}
		} else {
			redirectTo = "/superadmin/dashboard"
		}
		prepareAuthProfile(user)
		token, expiresIn, err := middleware.GenerateToken(middleware.AuthClaims{
			UserID:             user.Id,
			BadgeNumber:        user.BadgeNumber,
			Name:               user.Name,
			Role:               user.Role,
			CompanyID:          user.CompanyID,
			CompanyAuthVersion: companyVersion,
			DepartmentID:       user.DepartmentID,
		})
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"message": "Gagal membuat token.",
			})
			return
		}

		now := time.Now().UTC()
		_ = db.Model(&models.User{}).Where("id = ?", user.Id).UpdateColumn("last_login_at", now).Error
		user.LastLoginAt = &now

		c.JSON(http.StatusOK, gin.H{
			"status":  "success",
			"message": "Login berhasil.",
			"data": gin.H{
				"token":       token,
				"token_type":  "Bearer",
				"expires_in":  expiresIn,
				"redirect_to": redirectTo,
				"user":        user,
			},
		})
	}
}

// A badge is unique per company, not across tenants. A fallback tenant candidate
// can prove a credential for a remediation message, but cannot grant a session.
func loginCandidates(db *gorm.DB, badge string, companyID uint) (tenant, global *models.User, err error) {
	base := db.Where("badge_number = ?", badge).Session(&gorm.Session{})
	tenantQuery := base.Preload("Company").Preload("Department").
		Where("role IN ?", []string{models.RoleAdminAnper, models.RoleKaryawan}).Limit(2).Session(&gorm.Session{})
	var matches []models.User
	if companyID > 0 && uint64(companyID) <= math.MaxInt64 {
		if err := tenantQuery.Where("company_id = ?", companyID).Find(&matches).Error; err != nil {
			return nil, nil, err
		}
	}
	if len(matches) == 0 {
		if err := tenantQuery.Find(&matches).Error; err != nil {
			return nil, nil, err
		}
	}
	if len(matches) == 1 && (matches[0].Role == models.RoleAdminAnper || matches[0].Role == models.RoleKaryawan) {
		tenant = &matches[0]
	}
	var globalMatches []models.User
	if err := base.Where("role = ?", models.RoleSuperAdmin).Limit(2).Find(&globalMatches).Error; err != nil {
		return nil, nil, err
	}
	if len(globalMatches) == 1 && globalMatches[0].Role == models.RoleSuperAdmin {
		global = &globalMatches[0]
	}
	return tenant, global, nil
}

func loginPasswordMatches(user *models.User, password []byte) bool {
	hash := dummyLoginHash
	if user != nil {
		hash = user.Password
	}
	err := bcrypt.CompareHashAndPassword([]byte(hash), password)
	return err == nil && user != nil
}

func loginError(c *gin.Context, status int, message string) {
	c.AbortWithStatusJSON(status, gin.H{"status": "error", "message": message})
}

func prepareAuthProfile(user *models.User) {
	user.Password = ""
	if user.Role == models.RoleSuperAdmin {
		user.CompanyID, user.Company = 0, nil
		user.DepartmentID, user.Department = nil, nil
	}
}

// Me mengembalikan profil user dari token yang valid (handshake FE saat refresh).
func Me(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)

		var user models.User
		err := db.Preload("Department").Preload("Company").
			First(&user, claims.UserID).Error
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"status":  "error",
				"message": "Token tidak valid atau telah kedaluwarsa",
			})
			return
		}

		prepareAuthProfile(&user)
		c.JSON(http.StatusOK, gin.H{
			"status":  "success",
			"message": "OK",
			"data":    gin.H{"user": user},
		})
	}
}
