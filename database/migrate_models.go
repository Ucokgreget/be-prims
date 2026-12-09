package database

import (
	"be-prims/models"
	"fmt"

	"gorm.io/gorm"
)

// MigrateModels mengembalikan daftar model untuk AutoMigrate.
// Urutan mengikuti ketergantungan foreign key agar migrasi berhasil.
func MigrateModels() []any {
	return []any{
		&models.Company{},
		&models.Department{}, &models.Category{}, &models.Tag{},
		&models.User{},
		&models.Document{}, &models.Attachment{}, &models.DocumentDepartment{}, &models.DocumentTag{},
		&models.DocumentShared{}, &models.DocumentAccessLog{}, &models.AuditLog{}, &models.RevokedToken{},
	}
}

// DropModels mengembalikan model dalam urutan terbalik agar FK tidak menghalangi drop.
func DropModels() []any {
	models := MigrateModels()
	for i, j := 0, len(models)-1; i < j; i, j = i+1, j-1 {
		models[i], models[j] = models[j], models[i]
	}
	return models
}

// AutoMigrate menyiapkan skema secara idempotent tanpa menghapus data.
func AutoMigrate(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// AutoMigrate creates missing checks but does not replace the deployed > 0 check.
		if err := tx.Exec(`
IF EXISTS (SELECT 1 FROM sys.check_constraints
	WHERE parent_object_id = OBJECT_ID('companies')
	AND name = 'chk_companies_storage_quota_gb' AND definition NOT LIKE '%>=%')
	ALTER TABLE companies DROP CONSTRAINT chk_companies_storage_quota_gb;`).Error; err != nil {
			return fmt.Errorf("migrasi batas kuota perusahaan: %w", err)
		}
		if err := tx.AutoMigrate(MigrateModels()...); err != nil {
			return err
		}
		// Unik case-insensitive bahkan pada database dengan collation case-sensitive.
		// GORM tidak mengubah NULL menjadi NOT NULL pada kolom lama.
		err := tx.Exec(`
IF COLUMNPROPERTY(OBJECT_ID('companies'), 'name', 'AllowsNull') = 1
    ALTER TABLE companies ALTER COLUMN name nvarchar(150) NOT NULL;
IF EXISTS (SELECT 1 FROM sys.columns
    WHERE object_id = OBJECT_ID('companies') AND name = 'code'
    AND (is_nullable = 1 OR collation_name <> 'Latin1_General_100_CI_AS'))
BEGIN
    DROP INDEX idx_companies_code ON companies;
    ALTER TABLE companies ALTER COLUMN code nvarchar(50) COLLATE Latin1_General_100_CI_AS NOT NULL;
    CREATE UNIQUE INDEX idx_companies_code ON companies (code);
END;

-- SQL Server AlterColumn does not update an existing default constraint.
DECLARE @quotaDefault sysname;
SELECT @quotaDefault = dc.name FROM sys.default_constraints AS dc
JOIN sys.columns AS c ON c.object_id = dc.parent_object_id AND c.column_id = dc.parent_column_id
WHERE c.object_id = OBJECT_ID('companies') AND c.name = 'storage_quota_gb'
AND REPLACE(REPLACE(dc.definition, '(', ''), ')', '') <> '0';
IF @quotaDefault IS NOT NULL
BEGIN
	DECLARE @dropQuotaDefault nvarchar(max) = N'ALTER TABLE companies DROP CONSTRAINT ' + QUOTENAME(@quotaDefault);
	EXEC sys.sp_executesql @dropQuotaDefault;
END;
IF NOT EXISTS (SELECT 1 FROM sys.default_constraints AS dc
	JOIN sys.columns AS c ON c.object_id = dc.parent_object_id AND c.column_id = dc.parent_column_id
	WHERE c.object_id = OBJECT_ID('companies') AND c.name = 'storage_quota_gb')
	ALTER TABLE companies ADD CONSTRAINT DF_companies_storage_quota_gb DEFAULT (0) FOR storage_quota_gb;

UPDATE documents SET status = 'active' WHERE status IS NULL OR status = '';`).Error
		if err != nil {
			return fmt.Errorf("migrasi nama/kode/default kuota perusahaan (periksa NULL dan duplikat kode tanpa membedakan huruf besar/kecil): %w", err)
		}
		return nil
	})
}
