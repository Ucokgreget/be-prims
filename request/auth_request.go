package request

type LoginRequest struct {
	BadgeNumber string `json:"badge_number" validate:"required"`
	Password    string `json:"password" validate:"required"`
	CompanyID   *uint  `json:"company_id"`
}

type ForceChangePasswordRequest struct {
	CurrentPassword string `json:"current_password" validate:"required"`
	NewPassword     string `json:"new_password" validate:"required"`
	ConfirmPassword string `json:"confirm_password"`
}
