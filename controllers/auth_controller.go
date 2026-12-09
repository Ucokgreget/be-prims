package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"be-prims/request"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var validate = validator.New()

const (
	invalidCredentialMsg = "Nomor Badge, password, atau anak perusahaan yang Anda pilih tidak sesuai."
	selectCompanyMsg     = "Silakan pilih anak perusahaan tempat Anda terdaftar."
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

		var companyID uint
		if input.CompanyID != nil {
			companyID = *input.CompanyID
		}
		if len(input.Password) > 72 || utf16Length(input.BadgeNumber) > 50 {
			if companyID == 0 {
				loginError(c, http.StatusBadRequest, selectCompanyMsg)
			} else {
				loginError(c, http.StatusUnauthorized, invalidCredentialMsg)
			}
			return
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
		case companyID == 0:
			loginError(c, http.StatusBadRequest, selectCompanyMsg)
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

		if user.MustChangePassword {
			redirectTo = "/force-change-password"
		}

		now := time.Now().UTC()
		_ = db.Model(&models.User{}).Where("id = ?", user.Id).UpdateColumn("last_login_at", now).Error
		user.LastLoginAt = &now

		c.JSON(http.StatusOK, gin.H{
			"status":  "success",
			"message": "Login berhasil.",
			"data": gin.H{
				"token":                token,
				"token_type":           "Bearer",
				"expires_in":           expiresIn,
				"redirect_to":          redirectTo,
				"must_change_password": user.MustChangePassword,
				"user":                 user,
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
			"data": gin.H{
				"must_change_password": user.MustChangePassword,
				"user":                 user,
			},
		})
	}
}

// ForceChangePassword mengganti password awal akun dan mengubah flag must_change_password menjadi false.
func ForceChangePassword(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)

		var input request.ForceChangePasswordRequest
		if err := c.ShouldBindJSON(&input); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Password saat ini dan password baru wajib diisi.",
			})
			return
		}
		if strings.TrimSpace(input.CurrentPassword) == "" || strings.TrimSpace(input.NewPassword) == "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Password saat ini dan password baru wajib diisi.",
			})
			return
		}
		if len(input.CurrentPassword) > 72 || len(input.NewPassword) > 72 {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Password maksimal 72 karakter.",
			})
			return
		}
		if input.ConfirmPassword != "" && input.ConfirmPassword != input.NewPassword {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Konfirmasi password baru tidak cocok.",
			})
			return
		}
		if input.CurrentPassword == input.NewPassword {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Password baru tidak boleh sama dengan password saat ini.",
			})
			return
		}
		if msg := validatePasswordComplexity(input.NewPassword); msg != "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": msg,
			})
			return
		}

		claims := middleware.Claims(c)
		ctx := c.Request.Context()

		var user models.User
		if err := db.WithContext(ctx).Preload("Department").Preload("Company").First(&user, claims.UserID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
					"status":  "error",
					"message": "Akun tidak ditemukan atau sesi tidak valid.",
				})
				return
			}
			internalError(c)
			return
		}

		if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(input.CurrentPassword)); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Password sementara saat ini tidak sesuai.",
			})
			return
		}

		hash, err := bcrypt.GenerateFromPassword([]byte(input.NewPassword), bcrypt.DefaultCost)
		if err != nil {
			internalError(c)
			return
		}

		if err := db.WithContext(ctx).Model(&models.User{}).Where("id = ?", user.Id).Updates(map[string]any{
			"password":             string(hash),
			"must_change_password": false,
		}).Error; err != nil {
			internalError(c)
			return
		}

		user.MustChangePassword = false
		var companyVersion int64
		if user.Company != nil {
			companyVersion = user.Company.AuthVersion
		}
		prepareAuthProfile(&user)

		nextToken, expiresIn, err := middleware.GenerateToken(middleware.AuthClaims{
			UserID:             user.Id,
			BadgeNumber:        user.BadgeNumber,
			Name:               user.Name,
			Role:               user.Role,
			CompanyID:          user.CompanyID,
			CompanyAuthVersion: companyVersion,
			DepartmentID:       user.DepartmentID,
		})
		if err != nil {
			internalError(c)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status":  "success",
			"message": "Password baru berhasil disimpan.",
			"data": gin.H{
				"token":                nextToken,
				"token_type":           "Bearer",
				"expires_in":           expiresIn,
				"must_change_password": false,
				"user":                 user,
			},
		})
	}
}
