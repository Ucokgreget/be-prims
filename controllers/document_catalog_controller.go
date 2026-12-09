package controllers

import (
	"html"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"be-prims/middleware"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type catalogDocument struct {
	ID              uint    `json:"id"`
	DocumentNumber  string  `json:"document_number"`
	Title           string  `json:"title"`
	HierarchyLevel  string  `json:"hierarchy_level"`
	CategoryName    string  `json:"category_name"`
	DepartmentName  *string `json:"department_name"`
	PublicationDate string  `json:"publication_date"`
	AllowDownload   bool    `json:"allow_download"`
}

// GetDocumentCatalog lists public documents of the company in the bearer token.
func GetDocumentCatalog(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		companyID := middleware.Claims(c).CompanyID
		if companyID == 0 {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"success": false, "message": "Perusahaan tidak valid"})
			return
		}
		badFilter := func(message string) {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"success": false, "message": message})
		}
		params, err := url.ParseQuery(c.Request.URL.RawQuery)
		if err != nil {
			badFilter("Query string tidak valid")
			return
		}
		for key, values := range params {
			if len(values) > 1 {
				badFilter(key + " tidak boleh dikirim lebih dari sekali")
				return
			}
		}
		page, limit := 1, 10
		for key, target := range map[string]*int{"page": &page, "limit": &limit} {
			if params.Has(key) {
				value, err := strconv.Atoi(params.Get(key))
				if err != nil || value < 1 {
					badFilter(key + " harus bilangan bulat positif")
					return
				}
				*target = value
			}
		}
		if limit > 100 || page-1 > math.MaxInt32/limit {
			badFilter("limit maksimal 100 dan offset halaman tidak boleh melebihi 2147483647")
			return
		}

		conn := db.WithContext(c.Request.Context())
		base := conn.Table("documents AS d").
			Joins("JOIN categories AS cat ON cat.id = d.category_id AND cat.company_id = d.company_id").
			Where("d.company_id = ? AND d.is_private = ? AND (d.status IS NULL OR d.status <> ?)", companyID, false, "inactive")
		department := conn.Table("document_departments AS dd").
			Joins("JOIN departments AS dept ON dept.id = dd.department_id AND dept.company_id = d.company_id").
			Where("dd.document_id = d.id")

		if search := strings.TrimSpace(params.Get("search")); search != "" {
			if !utf8.ValidString(search) || utf8.RuneCountInString(search) > 200 || strings.ContainsRune(search, 0) {
				badFilter("search harus berupa teks dengan maksimal 200 karakter")
				return
			}
			pattern := "%" + auditSearchEscaper.Replace(search) + "%"
			if escaped := html.EscapeString(search); escaped != search {
				encodedPattern := "%" + auditSearchEscaper.Replace(escaped) + "%"
				base = base.Where("(LOWER(d.title) LIKE LOWER(?) ESCAPE '~' OR LOWER(d.title) LIKE LOWER(?) ESCAPE '~' OR LOWER(d.document_number) LIKE LOWER(?) ESCAPE '~')", pattern, encodedPattern, pattern)
			} else {
				base = base.Where("(LOWER(d.title) LIKE LOWER(?) ESCAPE '~' OR LOWER(d.document_number) LIKE LOWER(?) ESCAPE '~')", pattern, pattern)
			}
		}
		if params.Has("hierarchy_level") {
			switch level := params.Get("hierarchy_level"); level {
			case "SK_DIREKSI":
				base = base.Where("cat.level IS NULL")
			case "LEVEL_1", "LEVEL_2", "LEVEL_3", "LEVEL_4", "LEVEL_5":
				number, _ := strconv.Atoi(strings.TrimPrefix(level, "LEVEL_"))
				base = base.Where("cat.level = ?", number)
			default:
				badFilter("hierarchy_level harus LEVEL_1 sampai LEVEL_5 atau SK_DIREKSI")
				return
			}
		}
		for _, key := range []string{"id_category", "id_department", "id_tag"} {
			if params.Has(key) {
				id, err := strconv.ParseInt(params.Get(key), 10, 64)
				if err != nil || id < 1 {
					badFilter(key + " harus bilangan bulat positif")
					return
				}
				switch key {
				case "id_category":
					base = base.Where("d.category_id = ?", id)
				case "id_department":
					base = base.Where("EXISTS (?)", department.Session(&gorm.Session{}).Where("dept.id = ?", id).Select("1"))
				case "id_tag":
					tagQuery := conn.Table("document_tags AS dt").
						Where("dt.document_id = d.id AND dt.tag_id = ?", id).
						Select("1")
					base = base.Where("EXISTS (?)", tagQuery)
				}
			}
		}
		var dates [2]*time.Time
		for i, key := range []string{"start_date", "end_date"} {
			if params.Has(key) {
				raw := params.Get(key)
				day, err := time.Parse(time.DateOnly, raw)
				if err != nil || day.Year() < 1 || day.Format(time.DateOnly) != raw {
					badFilter(key + " harus berformat YYYY-MM-DD")
					return
				}
				dates[i] = &day
			}
		}
		start, end := dates[0], dates[1]
		if start != nil && end != nil && end.Before(*start) {
			badFilter("end_date tidak boleh lebih awal dari start_date")
			return
		}
		// Uploads store a calendar date in the server's local zone; compare the stored day, not the UTC instant.
		if start != nil {
			base = base.Where("CAST(d.publication_date AS date) >= CONVERT(date, ?, 23)", start.Format(time.DateOnly))
		}
		if end != nil {
			base = base.Where("CAST(d.publication_date AS date) <= CONVERT(date, ?, 23)", end.Format(time.DateOnly))
		}
		if params.Has("allow_download") {
			raw := params.Get("allow_download")
			if raw != "true" && raw != "false" {
				badFilter("allow_download harus true atau false")
				return
			}
			base = base.Where("d.allow_download = ?", raw == "true")
		}

		var total int64
		if err := base.Session(&gorm.Session{}).Select("COUNT_BIG(*)").Find(&total).Error; err != nil {
			internalError(c)
			return
		}
		items := []catalogDocument{}
		if err := base.Select(`d.id, d.document_number, d.title, d.allow_download,
			CONVERT(char(10), CAST(d.publication_date AS date), 23) AS publication_date, cat.name AS category_name,
			CASE WHEN cat.level IS NULL THEN 'SK_DIREKSI' ELSE CONCAT('LEVEL_', cat.level) END AS hierarchy_level`,
		).Order("d.created_at DESC, d.id DESC").Offset((page - 1) * limit).Limit(limit).Find(&items).Error; err != nil {
			internalError(c)
			return
		}
		if len(items) > 0 {
			docIDs := make([]uint, len(items))
			for i, item := range items {
				docIDs[i] = item.ID
			}
			type docDeptRow struct {
				DocumentID uint
				DeptID     uint
				Name       string
			}
			var deptRows []docDeptRow
			if err := conn.Table("document_departments AS dd").
				Select("DISTINCT dd.document_id, dept.id AS dept_id, dept.name").
				Joins("JOIN departments AS dept ON dept.id = dd.department_id AND dept.company_id = ?", companyID).
				Where("dd.document_id IN ?", docIDs).
				Order("dd.document_id ASC, dept.id ASC").
				Scan(&deptRows).Error; err != nil {
				internalError(c)
				return
			}
			byDoc := make(map[uint][]string, len(items))
			for _, row := range deptRows {
				if name := strings.TrimSpace(row.Name); name != "" {
					byDoc[row.DocumentID] = append(byDoc[row.DocumentID], name)
				}
			}
			for i := range items {
				if names := byDoc[items[i].ID]; len(names) > 0 {
					joined := strings.Join(names, ", ")
					items[i].DepartmentName = &joined
				}
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"data":    items,
			"pagination": gin.H{"page": page, "limit": limit, "total_records": total,
				"total_pages": (total + int64(limit) - 1) / int64(limit)},
		})
	}
}
