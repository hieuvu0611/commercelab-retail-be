package mfa

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

const (
	issuer            = "CommerceLab"
	periodSeconds     = 30
	allowedSkewSteps  = 1
	recoveryCodeCount = 10
	recoveryCodeBytes = 8
)

var errMalformedSecret = errors.New("stored MFA secret is unreadable")

type Vault struct {
	aead     cipher.AEAD
	previous cipher.AEAD
}

func NewVault(key string, previousKeys ...string) (*Vault, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	vault := &Vault{aead: aead}
	for _, previous := range previousKeys {
		if previous == "" {
			continue
		}
		if vault.previous, err = newAEAD(previous); err != nil {
			return nil, err
		}
	}
	return vault, nil
}

func newAEAD(key string) (cipher.AEAD, error) {
	sum := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (v *Vault) Seal(plain, userID string) (string, error) {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(v.aead.Seal(nonce, nonce, []byte(plain), []byte(userID))), nil
}

func (v *Vault) Open(sealed, userID string) (string, error) {
	plain, err := open(v.aead, sealed, userID)
	if err != nil && v.previous != nil {
		return open(v.previous, sealed, userID)
	}
	return plain, err
}

func (v *Vault) Reseal(sealed, userID string) (string, bool, error) {
	if _, err := open(v.aead, sealed, userID); err == nil {
		return sealed, false, nil
	}
	plain, err := v.Open(sealed, userID)
	if err != nil {
		return "", false, err
	}
	resealed, err := v.Seal(plain, userID)
	if err != nil {
		return "", false, err
	}
	return resealed, true, nil
}

func open(aead cipher.AEAD, sealed, userID string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < aead.NonceSize() {
		return "", errMalformedSecret
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], []byte(userID))
	if err != nil {
		return "", errMalformedSecret
	}
	return string(plain), nil
}

func NewSecret(account string) (secret, uri string, err error) {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: issuer, AccountName: account, Period: periodSeconds})
	if err != nil {
		return "", "", err
	}
	return key.Secret(), key.URL(), nil
}

func CodeAt(secret string, at time.Time) (string, error) {
	return totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{
		Period: periodSeconds, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
}

func MatchStep(secret, code string, now time.Time) (int64, bool) {
	code = strings.TrimSpace(code)
	for offset := -allowedSkewSteps; offset <= allowedSkewSteps; offset++ {
		at := now.Add(time.Duration(offset*periodSeconds) * time.Second)
		expected, err := CodeAt(secret, at)
		if err == nil && subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			return at.Unix() / periodSeconds, true
		}
	}
	return 0, false
}

func NewRecoveryCodes() (codes, hashes []string, err error) {
	for range recoveryCodeCount {
		buf := make([]byte, recoveryCodeBytes)
		if _, err := rand.Read(buf); err != nil {
			return nil, nil, err
		}
		code := hex.EncodeToString(buf)
		codes = append(codes, code)
		hashes = append(hashes, HashRecoveryCode(code))
	}
	return codes, hashes, nil
}

func HashRecoveryCode(code string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(code))))
	return hex.EncodeToString(sum[:])
}
