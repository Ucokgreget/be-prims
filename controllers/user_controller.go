package controllers

import (
	"be-prims/middleware"
	"be-prims/models"
	"be-prims/request"
	"errors"
	"html"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
)

type userListItem struct {
	ID          uint   `json:"id"`
	BadgeNumber string `json:"badge_number"`
	Name        string `json:"name"`
	Jabatan     string `json:"jabatan"`
	Role        string `json:"role"`
	Status      string `json:"status"`
	Department  *struct {
		ID   uint   `json:"id"`
		Name string `json:"name"`
	} `json:"department"`
	CreatedAt time.Time `json:"created_at"`
}

// ListUsers mengembalikan daftar karyawan dalam company pemanggil.
func ListUsers(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)

		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "10"))
		search := c.Query("search")
		idDept := c.Query("id_department")
		status := c.Query("status")

		tx := db.WithContext(c.Request.Context()).Model(&models.User{}).
			Where("company_id = ? AND role = ?", claims.CompanyID, models.RoleKaryawan)

		if search != "" {
			tx = tx.Where("(LOWER(name) LIKE LOWER(?) OR LOWER(badge_number) LIKE LOWER(?))", "%"+search+"%", "%"+search+"%")
		}
		if idDept != "" {
			tx = tx.Where("department_id = ?", idDept)
		}
		if status != "" {
			tx = tx.Where("status = ?", status)
		}

		var total int64
		if err := tx.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			internalError(c)
			return
		}

		var users []models.User
		if err := tx.Preload("Department").
			Order("created_at DESC").
			Offset((page - 1) * limit).
			Limit(limit).
			Find(&users).Error; err != nil {
			internalError(c)
			return
		}

		items := make([]userListItem, len(users))
		for i, u := range users {
			items[i].ID = u.Id
			items[i].BadgeNumber = u.BadgeNumber
			items[i].Name = u.Name
			items[i].Jabatan = u.Jabatan
			items[i].Role = u.Role
			items[i].Status = u.Status
			items[i].CreatedAt = u.CreatedAt
			if u.Department != nil {
				items[i].Department = &struct {
					ID   uint   `json:"id"`
					Name string `json:"name"`
				}{u.Department.Id, u.Department.Name}
			}
		}

		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "Data karyawan berhasil diambil.",
			"data":    items,
			"pagination": gin.H{
				"current_page":  page,
				"per_page":      limit,
				"total_records": total,
				"total_pages":   (total + int64(limit) - 1) / int64(limit),
			},
		})
	}
}

type superadminUserListItem struct {
	ID          uint      `json:"id"`
	BadgeNumber string    `json:"badge_number"`
	Name        string    `json:"name"`
	Jabatan     string    `json:"jabatan"`
	Role        string    `json:"role"`
	Status      string    `json:"status"`
	CompanyID   uint      `json:"company_id"`
	CreatedAt   time.Time `json:"created_at"`
}

func ListSuperadminUsers(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		page, pageErr := strconv.Atoi(c.DefaultQuery("page", "1"))
		limit, limitErr := strconv.Atoi(c.DefaultQuery("limit", "10"))
		if limitErr != nil || limit < 1 || limit > 100 {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "limit harus bilangan bulat antara 1 dan 100"})
			return
		}
		if pageErr != nil || page < 1 || page-1 > math.MaxInt32/limit {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "page tidak valid atau terlalu besar"})
			return
		}

		q := db.WithContext(c.Request.Context()).Model(&models.User{})
		var total int64
		items := []superadminUserListItem{}
		if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			internalError(c)
			return
		}
		if err := q.Select("id", "badge_number", "name", "jabatan", "role", "status", "company_id", "created_at").
			Order("created_at DESC, id DESC").Offset((page - 1) * limit).Limit(limit).Find(&items).Error; err != nil {
			internalError(c)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"status": "success", "data": items,
			"pagination": gin.H{"current_page": page, "limit": limit, "total": total},
		})
	}
}

// CreateUser mendaftarkan karyawan baru dalam company pemanggil.
func CreateUser(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)

		var input request.CreateUserRequest
		if err := c.ShouldBindJSON(&input); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Data tidak valid: " + err.Error(),
			})
			return
		}
		if msg := validatePasswordComplexity(input.Password); msg != "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": msg,
			})
			return
		}

		// Validasi department exists dalam company ini
		var dept models.Department
		if err := db.Where("id = ? AND company_id = ?", input.DepartmentID, claims.CompanyID).
			First(&dept).Error; err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"status":  "error",
				"message": "Departemen tidak ditemukan.",
			})
			return
		}

		hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"success":    false,
				"message":    "Gagal memproses password.",
				"error_code": "INTERNAL_ERROR",
			})
			return
		}

		user := models.User{
			BadgeNumber:  input.BadgeNumber,
			Name:         html.EscapeString(input.Name),
			Jabatan:      html.EscapeString(input.Jabatan),
			Password:     string(hash),
			Role:         models.RoleKaryawan,
			Status:       models.StatusActive,
			DepartmentID: &input.DepartmentID,
			CompanyID:    claims.CompanyID,
		}
		if err := db.Create(&user).Error; err != nil {
			if errors.Is((sqlserver.Dialector{}).Translate(err), gorm.ErrDuplicatedKey) {
				c.AbortWithStatusJSON(http.StatusConflict, gin.H{
					"status":  "error",
					"message": "No. Badge tersebut sudah terdaftar di sistem.",
				})
				return
			}
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"success":    false,
				"message":    "Gagal menyimpan karyawan baru.",
				"error_code": "INTERNAL_ERROR",
			})
			return
		}

		c.JSON(http.StatusCreated, gin.H{
			"success": true,
			"message": "Karyawan baru berhasil didaftarkan.",
			"data": gin.H{
				"id":            user.Id,
				"badge_number":  user.BadgeNumber,
				"name":          user.Name,
				"jabatan":       user.Jabatan,
				"role":          user.Role,
				"status":        user.Status,
				"id_department": user.DepartmentID,
				"created_at":    user.CreatedAt,
			},
		})
	}
}

// UpdateUserStatus mengubah status aktif/inactive karyawan dalam company pemanggil.
func UpdateUserStatus(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)

		id, err := strconv.Atoi(c.Param("id"))
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"success":    false,
				"message":    "ID pengguna tidak valid.",
				"error_code": "VALIDATION_ERROR",
			})
			return
		}

		var input request.UpdateUserStatusRequest
		if err := c.ShouldBindJSON(&input); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"success":    false,
				"message":    "Data tidak valid: " + err.Error(),
				"error_code": "VALIDATION_ERROR",
			})
			return
		}

		// Load user dengan tenant scoping — 404 kalau tidak ada atau beda company
		var user models.User
		if err := db.Where("id = ? AND company_id = ?", id, claims.CompanyID).
			First(&user).Error; err != nil {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
				"success":    false,
				"message":    "Pengguna tidak ditemukan.",
				"error_code": "NOT_FOUND",
			})
			return
		}

		if user.Role != models.RoleKaryawan {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"success":    false,
				"message":    "Anda tidak diizinkan mengubah status akun Admin Anper atau Superadmin.",
				"error_code": "FORBIDDEN",
			})
			return
		}

		// Cegah self-deactivate
		if user.Id == claims.UserID {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"success":    false,
				"message":    "Anda tidak dapat menonaktifkan akun Anda sendiri.",
				"error_code": "CANNOT_DEACTIVATE_SELF",
			})
			return
		}

		if err := db.Model(&user).Update("status", input.Status).Error; err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"success":    false,
				"message":    "Gagal memperbarui status.",
				"error_code": "INTERNAL_ERROR",
			})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "Status akun berhasil diperbarui menjadi " + input.Status + ".",
			"data": gin.H{
				"id":         user.Id,
				"status":     user.Status,
				"updated_at": user.UpdatedAt,
			},
		})
	}
}

// ListDepartments mengembalikan daftar departemen untuk dropdown.
func ListDepartments(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := middleware.Claims(c)

		var depts []models.Department
		if err := db.WithContext(c.Request.Context()).Where("company_id = ?", claims.CompanyID).
			Order("name ASC").Find(&depts).Error; err != nil {
			internalError(c)
			return
		}

		type deptItem struct {
			ID          uint   `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		items := make([]deptItem, len(depts))
		for i, d := range depts {
			items[i] = deptItem{d.Id, d.Name, d.Description}
		}

		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "Data departemen berhasil dimuat.",
			"data":    items,
		})
	}
}
