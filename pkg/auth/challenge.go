package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	challengeTokenType = "MFA_CHALLENGE"
	challengeKeyLabel  = "mfa-challenge"
	ChallengeTokenTTL  = 5 * time.Minute
)

func challengeSecret(accessSecret string) string {
	mac := hmac.New(sha256.New, []byte(accessSecret))
	mac.Write([]byte(challengeKeyLabel))
	return string(mac.Sum(nil))
}

func SignChallengeToken(userID, fingerprint string) (string, error) {
	secrets, err := currentSecrets()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	claims := Claims{
		UserID:    userID,
		TokenType: challengeTokenType,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        fingerprint,
			Subject:   userID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ChallengeTokenTTL)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(challengeSecret(secrets.Access)))
}

func ParseChallengeToken(token string) (*Claims, error) {
	secrets, err := currentSecrets()
	if err != nil {
		return nil, err
	}
	previous := ""
	if secrets.PreviousAccess != "" {
		previous = challengeSecret(secrets.PreviousAccess)
	}
	return parseWithRotation(token, challengeSecret(secrets.Access), previous, challengeTokenType)
}
