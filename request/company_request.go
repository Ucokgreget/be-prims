package request

type CompanyRequest struct {
	Name           string `json:"name"`
	Code           string `json:"code"`
	StorageQuotaGB *int   `json:"storage_quota_gb"` // Optional metadata; 0 means unlimited. Uploads are not quota-limited.
	Address        string `json:"address"`
}
