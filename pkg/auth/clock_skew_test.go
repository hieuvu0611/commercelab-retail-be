package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const toleratedSkew = 30 * time.Second

func TestAccessTokenFromASkewedIssuerIsAccepted(t *testing.T) {
	secrets := Secrets{Access: "access-secret-for-clock-skew-tests-0123", Refresh: "refresh-secret-for-clock-skew-tests-012"}
	if err := Configure(secrets); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)

	for name, offset := range map[string]time.Duration{"issuer ahead": toleratedSkew, "issuer behind": -toleratedSkew} {
		issuedAt := time.Now().Add(offset)
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, Claims{
			UserID: "u-1", TokenType: "ACCESS",
			RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(issuedAt), ExpiresAt: jwt.NewNumericDate(issuedAt.Add(15 * time.Minute))},
		}).SignedString([]byte(secrets.Access))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseAccessToken(token); err != nil {
			t.Errorf("%s by %s: %v", name, toleratedSkew, err)
		}
	}
}
