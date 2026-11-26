package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type JWTHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type JWTClaims struct {
	Sub     string `json:"sub"`
	Role    string `json:"role"`
	IsAdmin bool   `json:"is_admin"`
	Iat     int64  `json:"iat"`
	Exp     int64  `json:"exp"`
	Jti     string `json:"jti"`
}

type JWTManager struct {
	secret  []byte
	ttl     time.Duration
	mu      sync.RWMutex
	revoked map[string]int64
}

func NewJWTManager(secretFile string, ttl time.Duration) (*JWTManager, error) {
	secret, err := loadOrCreateJWTSecret(secretFile)
	if err != nil {
		return nil, err
	}
	return &JWTManager{
		secret:  secret,
		ttl:     ttl,
		revoked: make(map[string]int64),
	}, nil
}

func loadOrCreateJWTSecret(secretFile string) ([]byte, error) {
	if envSecret := strings.TrimSpace(os.Getenv("CLOUD_JWT_SECRET")); envSecret != "" {
		return []byte(envSecret), nil
	}

	data, err := os.ReadFile(secretFile)
	if err == nil {
		trimmed := strings.TrimSpace(string(data))
		if len(trimmed) >= 32 {
			return []byte(trimmed), nil
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("генерация JWT-секрета: %w", err)
	}
	encoded := hex.EncodeToString(raw)

	dir := filepath.Dir(secretFile)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(secretFile, []byte(encoded+"\n"), 0600); err != nil {
		return nil, fmt.Errorf("сохранение JWT-секрета: %w", err)
	}
	return []byte(encoded), nil
}

func (m *JWTManager) Issue(username string, isAdmin bool) (string, JWTClaims, error) {
	jtiBytes := make([]byte, 12)
	if _, err := rand.Read(jtiBytes); err != nil {
		return "", JWTClaims{}, err
	}

	now := time.Now().UTC()
	role := "user"
	if isAdmin {
		role = "admin"
	}

	claims := JWTClaims{
		Sub:     username,
		Role:    role,
		IsAdmin: isAdmin,
		Iat:     now.Unix(),
		Exp:     now.Add(m.ttl).Unix(),
		Jti:     hex.EncodeToString(jtiBytes),
	}

	headerBytes, err := json.Marshal(JWTHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", JWTClaims{}, err
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", JWTClaims{}, err
	}

	headerB64 := base64.RawURLEncoding.EncodeToString(headerBytes)
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := headerB64 + "." + payloadB64

	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(signingInput))
	sigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	return signingInput + "." + sigB64, claims, nil
}

func (m *JWTManager) Verify(token string) (JWTClaims, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return JWTClaims{}, errors.New("неверный формат JWT")
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return JWTClaims{}, errors.New("повреждён заголовок JWT")
	}
	var hdr JWTHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return JWTClaims{}, errors.New("некорректный JSON заголовка JWT")
	}
	if hdr.Alg != "HS256" {
		return JWTClaims{}, errors.New("неподдерживаемый алгоритм JWT")
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return JWTClaims{}, errors.New("повреждена подпись JWT")
	}

	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	expectedSig := mac.Sum(nil)

	if subtle.ConstantTimeCompare(sigBytes, expectedSig) != 1 {
		return JWTClaims{}, errors.New("неверная подпись JWT")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return JWTClaims{}, errors.New("повреждён payload JWT")
	}
	var claims JWTClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return JWTClaims{}, errors.New("некорректный JSON payload JWT")
	}

	if claims.Sub == "" {
		return JWTClaims{}, errors.New("пустой субъект JWT")
	}
	nowUnix := time.Now().UTC().Unix()
	if claims.Exp <= nowUnix {
		return JWTClaims{}, errors.New("срок действия JWT истёк")
	}

	if claims.Jti != "" && m.isRevoked(claims.Jti) {
		return JWTClaims{}, errors.New("токен отозван")
	}

	return claims, nil
}

func (m *JWTManager) Revoke(jti string, exp int64) {
	if jti == "" {
		return
	}
	nowUnix := time.Now().UTC().Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.revoked) > 256 {
		for k, v := range m.revoked {
			if v <= nowUnix {
				delete(m.revoked, k)
			}
		}
	}
	m.revoked[jti] = exp
}

func (m *JWTManager) isRevoked(jti string) bool {
	m.mu.RLock()
	exp, ok := m.revoked[jti]
	m.mu.RUnlock()
	if !ok {
		return false
	}
	if exp <= time.Now().UTC().Unix() {
		m.mu.Lock()
		delete(m.revoked, jti)
		m.mu.Unlock()
		return false
	}
	return true
}
