package middleware

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const TokenTTL = 8 * time.Hour

// apiAudience menandai token autentikasi API. Token sesi viewer PDF memakai
// audience berbeda (view_token.go) sehingga token yang bocor lewat URL stream
// tidak bisa dipakai sebagai Bearer API, dan sebaliknya.
const apiAudience = "api"

type AuthClaims struct {
	UserID             uint   `json:"user_id"`
	Name               string `json:"name"`
	BadgeNumber        string `json:"badge_number"`
	Role               string `json:"role"`
	CompanyID          uint   `json:"id_company"`
	CompanyAuthVersion int64  `json:"company_auth_version,omitempty"`
	DepartmentID       *uint  `json:"id_department"`
	jwt.RegisteredClaims
}

func jwtSecret() ([]byte, error) {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return nil, errors.New("Tidak ada JWT_SECRET")
	}

	return []byte(secret), nil
}

func GenerateToken(claims AuthClaims) (string, int64, error) {
	secret, err := jwtSecret()
	if err != nil {
		return "", 0, err
	}

	now := time.Now()
	claims.RegisteredClaims = jwt.RegisteredClaims{
		ID:        uuid.NewString(),
		Audience:  jwt.ClaimStrings{apiAudience},
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(TokenTTL)),
	}

	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		return "", 0, err
	}

	return token, int64(TokenTTL / time.Second), nil
}

func ParseToken(tokenString string) (*AuthClaims, error) {
	secret, err := jwtSecret()
	if err != nil {
		return nil, err
	}

	token, err := jwt.ParseWithClaims(tokenString, &AuthClaims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("Signing method tidak valid")
		}
		return secret, nil
	},
		jwt.WithAudience(apiAudience),
		jwt.WithExpirationRequired(),
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	)
	if err != nil {
		return nil, err
	}

	claims, ok := token.Claims.(*AuthClaims)
	if !ok {
		return nil, errors.New("claims tidak valid")
	}
	if claims.ID == "" {
		// Legacy tokens have no jti. Hash the verified signature bytes, not their encoding.
		digest := sha256.Sum256(token.Signature)
		claims.ID = hex.EncodeToString(digest[:])
	}
	return claims, nil
}
