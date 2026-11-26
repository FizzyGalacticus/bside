package sso

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Signer seals small JSON payloads into tamper-proof cookie values. The
// payload is readable by the browser, so never put secrets in it beyond
// short-lived, single-use flow values.
type Signer struct {
	key []byte
}

// NewSigner returns a signer using key (at least 32 random bytes).
func NewSigner(key []byte) *Signer { return &Signer{key: key} }

type envelope struct {
	Exp  int64           `json:"exp"`
	Data json.RawMessage `json:"d"`
}

// Seal encodes v so it expires after ttl.
func (s *Signer) Seal(v any, ttl time.Duration) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(envelope{Exp: time.Now().Add(ttl).Unix(), Data: data})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return payload + "." + s.mac(payload), nil
}

// Open verifies and decodes a sealed value into v.
func (s *Signer) Open(sealed string, v any) error {
	payload, sig, ok := strings.Cut(sealed, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(s.mac(payload))) {
		return errors.New("invalid or tampered value")
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return err
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return err
	}
	if time.Now().Unix() > env.Exp {
		return errors.New("expired")
	}
	return json.Unmarshal(env.Data, v)
}

func (s *Signer) mac(payload string) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
