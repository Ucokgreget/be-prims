package controllers

import (
	"strings"
	"testing"
)

func TestValidatePasswordComplexity(t *testing.T) {
	cases := []struct {
		name     string
		password string
		wantOK   bool
	}{
		{"lowercase only", "passwordku", false},
		{"uppercase only", "PASSWORDKU", false},
		{"digits only", "12345678", false},
		{"upper and lower without digit or symbol", "PasswordKu", false},
		{"too short with all classes", "Aa1!xyz", false},
		{"too long for bcrypt", "Aa1!" + strings.Repeat("x", 70), false},
		{"upper lower and digit", "Password1", true},
		{"upper lower and symbol", "Password!", true},
		{"full strong password", "Prims@2026!", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := validatePasswordComplexity(tc.password)
			if tc.wantOK && msg != "" {
				t.Fatalf("password %q rejected unexpectedly: %s", tc.password, msg)
			}
			if !tc.wantOK && msg == "" {
				t.Fatalf("password %q accepted unexpectedly", tc.password)
			}
		})
	}
}
