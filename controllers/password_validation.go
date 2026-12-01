package controllers

import (
	"unicode"
	"unicode/utf8"
)

const passwordComplexityMessage = "Password minimal 8 karakter dan wajib mengandung huruf besar, huruf kecil, serta angka atau simbol."

// validatePasswordComplexity enforces DEV-16762 password policy:
// minimum 8 characters, maximum 72 bytes (bcrypt limit), at least one uppercase
// letter, one lowercase letter, and one digit or symbol.
func validatePasswordComplexity(password string) string {
	if len(password) > 72 {
		return "Password baru maksimal 72 byte"
	}
	if utf8.RuneCountInString(password) < 8 {
		return passwordComplexityMessage
	}
	var hasUpper, hasLower, hasDigitOrSymbol bool
	for _, r := range password {
		switch {
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsDigit(r), unicode.IsPunct(r), unicode.IsSymbol(r):
			hasDigitOrSymbol = true
		}
	}
	if !hasUpper || !hasLower || !hasDigitOrSymbol {
		return passwordComplexityMessage
	}
	return ""
}
