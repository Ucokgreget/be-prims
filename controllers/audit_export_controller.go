package controllers

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"be-prims/audit"
	"be-prims/middleware"
	"be-prims/models"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"
	"gorm.io/gorm"
)

const auditExportBudget = 64 << 20

var auditExportTooLarge = errors.New("data melebihi batas ekspor")

var auditExportColumns = [...]string{
	"No.", "Waktu Kejadian (WIB)", "No. Badge", "Nama Karyawan", "Departemen / Unit Kerja",
	"Nomor Dokumen", "Judul Dokumen", "Tipe Aksi", "Alamat IP Pengakses", "Host / Perangkat",
}

func ExportAuditLogs(db *gorm.DB) gin.HandlerFunc {
	// Bound concurrent DB scans, temporary disk usage, and workbook compression.
	slots := make(chan struct{}, 2)
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		claims := middleware.Claims(c)
		isSuperAdmin := claims.Role == models.RoleSuperAdmin
		if (claims.Role != models.RoleAdminAnper && !isSuperAdmin) || (!isSuperAdmin && claims.CompanyID == 0) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"status": "error", "message": "Ekspor memerlukan akun admin dengan perusahaan yang valid"})
			return
		}
		params, err := url.ParseQuery(c.Request.URL.RawQuery)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Query string tidak valid"})
			return
		}
		for _, key := range [...]string{"format", "action", "search", "start_date", "end_date", "company_id"} {
			if len(params[key]) > 1 {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"status": "error", "message": key + " tidak boleh dikirim lebih dari sekali"})
				return
			}
		}
		format := c.DefaultQuery("format", "xlsx")
		if format != "xlsx" && format != "csv" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"status": "error", "message": "format harus xlsx atau csv"})
			return
		}
		targetCompanyID := claims.CompanyID
		if isSuperAdmin && targetCompanyID == 0 {
			if rawCompanyID := strings.TrimSpace(c.Query("company_id")); rawCompanyID != "" {
				parsedID, parseErr := strconv.ParseInt(rawCompanyID, 10, 64)
				if parseErr != nil || parsedID < 1 {
					c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"status": "error", "message": "company_id harus bilangan bulat positif"})
					return
				}
				targetCompanyID = uint(parsedID)
			}
		}
		ctx := c.Request.Context()
		conn := db.WithContext(ctx)
		query := conn.Table("document_access_logs AS l").
			Joins("JOIN users AS u ON u.id = l.user_id").
			Joins("JOIN companies AS co ON co.id = u.company_id").
			Joins("JOIN documents AS d ON d.id = l.document_id AND d.company_id = u.company_id").
			Joins("LEFT JOIN departments AS dept ON dept.id = u.department_id AND dept.company_id = u.company_id").
			Where("l.action IN (?, ?)", audit.ActionView, audit.ActionDownload)
		if targetCompanyID > 0 {
			query = query.Where("u.company_id = ?", targetCompanyID)
		}
		base, message := filterAuditLogs(c, query, false)
		if message != "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"status": "error", "message": message})
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			c.Header("Retry-After", "60")
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "Ekspor sedang penuh. Silakan coba lagi."})
			return
		}
		companyCode := "HOLDING"
		if targetCompanyID > 0 {
			var company models.Company
			switch err := conn.Select("code").Take(&company, "id = ?", targetCompanyID).Error; {
			case errors.Is(err, gorm.ErrRecordNotFound):
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"status": "error", "message": "Perusahaan tidak valid"})
				return
			case err != nil:
				internalError(c)
				return
			}
			companyCode = company.Code
		}

		// Finish the report before committing headers, so generation errors never return a partial file as HTTP 200.
		output, err := os.CreateTemp("", "prims-audit-*")
		if err != nil {
			internalError(c)
			return
		}
		defer os.Remove(output.Name())
		defer output.Close()
		if err := writeAuditExport(ctx, output, base, format); err != nil {
			if errors.Is(err, auditExportTooLarge) {
				c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": "Data melebihi batas ekspor. Persempit rentang tanggal atau gunakan CSV untuk sel Excel yang terlalu panjang."})
			} else if ctx.Err() == nil {
				internalError(c)
			}
			return
		}
		info, err := output.Stat()
		if err != nil {
			internalError(c)
			return
		}
		if _, err := output.Seek(0, io.SeekStart); err != nil {
			internalError(c)
			return
		}
		code := strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
				return r
			}
			return '_'
		}, companyCode)
		if code == "" {
			code = strconv.FormatUint(uint64(targetCompanyID), 10)
		}
		filename := "Audit_Log_" + code + "_" + time.Now().In(wibZone).Format(time.DateOnly) + "." + format
		mediaType := "text/csv; charset=utf-8"
		if format == "xlsx" {
			mediaType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		}
		c.Header("Access-Control-Expose-Headers", "Content-Disposition")
		c.DataFromReader(http.StatusOK, info.Size(), mediaType, output,
			map[string]string{"Content-Disposition": "attachment; filename=" + strconv.Quote(filename)})
	}
}

func writeAuditExport(ctx context.Context, output io.Writer, base *gorm.DB, format string) error {
	if format == "csv" {
		return spoolAuditRows(base, output, nil)
	}

	// Excelize requires column widths before rows; spool one DB result to disk to measure without a second query.
	spool, err := os.CreateTemp("", "prims-audit-rows-*")
	if err != nil {
		return err
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	var widths [len(auditExportColumns)]int
	if err := spoolAuditRows(base, spool, &widths); err != nil {
		return err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return writeAuditWorkbook(ctx, output, spool, widths)
}

func spoolAuditRows(base *gorm.DB, output io.Writer, widths *[len(auditExportColumns)]int) error {
	rows, err := base.Select(`l.accessed_at, u.badge_number, u.name, dept.name,
		d.document_number, d.title, l.action, l.ip_address, l.host_name, l.device_info`).Order("l.accessed_at DESC, l.id DESC").Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	w := csv.NewWriter(output)
	if err := w.Write(auditExportColumns[:]); err != nil {
		return err
	}
	if widths != nil {
		for i, header := range auditExportColumns {
			widths[i] = utf8.RuneCountInString(header) + 4
		}
	}
	budget := auditExportBudget
	for n := 1; rows.Next(); n++ {
		var accessedAt sql.NullTime
		var badge, name, dept, number, title, action, ip, hostName, deviceInfo sql.NullString
		if err := rows.Scan(&accessedAt, &badge, &name, &dept, &number, &title, &action, &ip, &hostName, &deviceInfo); err != nil {
			return err
		}
		date := ""
		if accessedAt.Valid {
			date = accessedAt.Time.In(wibZone).Format(time.DateTime)
		}
		hostOrDevice := strings.TrimSpace(hostName.String)
		if hostOrDevice == "" || hostOrDevice == "-" {
			hostOrDevice = strings.TrimSpace(deviceInfo.String)
		}
		if hostOrDevice == "" {
			hostOrDevice = "-"
		}
		record := []string{strconv.Itoa(n), date, badge.String, name.String, dept.String, number.String, title.String, action.String, ip.String, hostOrDevice}
		budget -= 128 // Include a per-row serialization allowance, even when metadata is blank.
		for i, value := range record {
			budget -= 2 * len(value)
			if widths == nil {
				record[i] = safeAuditCSVCell(value)
				continue
			}
			if len(value) > excelize.TotalCellChars && utf16Length(value) > excelize.TotalCellChars {
				return auditExportTooLarge
			}
			for line := range strings.SplitSeq(value, "\n") {
				widths[i] = max(widths[i], min(76, utf8.RuneCountInString(line)+4))
			}
		}
		if budget < 0 || widths != nil && n >= excelize.TotalRows {
			return auditExportTooLarge
		}
		if err := w.Write(record); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Flush()
	return w.Error()
}

func safeAuditCSVCell(value string) string {
	trimmed := strings.TrimLeftFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
	first, _ := utf8.DecodeRuneInString(trimmed)
	if strings.ContainsRune("=+-@＝＋－＠", first) || strings.HasPrefix(value, "\t") ||
		strings.HasPrefix(value, "\r") || strings.HasPrefix(value, "\n") {
		return "'" + value
	}
	return value
}

func writeAuditWorkbook(ctx context.Context, output io.Writer, source io.Reader, widths [len(auditExportColumns)]int) error {
	book := excelize.NewFile()
	defer book.Close()
	const sheet = "Audit Log"
	if err := book.SetSheetName("Sheet1", sheet); err != nil {
		return err
	}
	header, err := book.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true}, Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"E2E8F0"}},
	})
	if err != nil {
		return err
	}
	body, err := book.NewStyle(&excelize.Style{Alignment: &excelize.Alignment{WrapText: true, Vertical: "top"}})
	if err != nil {
		return err
	}
	stream, err := book.NewStreamWriter(sheet)
	if err != nil {
		return err
	}
	for i, width := range widths {
		if err := stream.SetColWidth(i+1, i+1, float64(width)); err != nil {
			return err
		}
	}
	r := csv.NewReader(source)
	for row := 1; ; row++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		values, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		cells := make([]any, len(values))
		lines := 1
		for i, value := range values {
			cells[i] = value // Strings are typed cells, not Excel formulas or numeric badges.
			count := 0
			for line := range strings.SplitSeq(value, "\n") {
				count += max(1, (utf8.RuneCountInString(line)+widths[i]-5)/(widths[i]-4))
			}
			lines = max(lines, count)
		}
		style := body
		if row == 1 {
			style = header
		} else {
			cells[0] = row - 1
		}
		if err := stream.SetRow("A"+strconv.Itoa(row), cells, excelize.RowOpts{
			StyleID: style, Height: min(excelize.MaxRowHeight, float64(15*lines+3)),
		}); err != nil {
			return err
		}
	}
	if err := stream.Flush(); err != nil {
		return err
	}
	return book.Write(output)
}
