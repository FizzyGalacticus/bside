package webpush

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// decrypt performs the user-agent side of RFC 8291 to verify encrypt.
func decrypt(t *testing.T, ua *ecdh.PrivateKey, authSecret, body []byte) []byte {
	t.Helper()
	salt := body[:16]
	rs := binary.BigEndian.Uint32(body[16:20])
	idLen := int(body[20])
	asPublicRaw := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]
	if rs != 4096 {
		t.Fatalf("unexpected record size %d", rs)
	}
	asPublic, err := ecdh.P256().NewPublicKey(asPublicRaw)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(asPublic)
	prkKey, _ := hkdf.Extract(sha256.New, shared, authSecret)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(asPublicRaw), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain[len(plain)-1] != 0x02 {
		t.Fatal("missing final record delimiter")
	}
	return plain[:len(plain)-1]
}

func TestSendRoundTrip(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)

	var gotBody []byte
	var gotAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	keys, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := ParseKeys(keys.PrivateString())
	if err != nil || reloaded.PublicString() != keys.PublicString() {
		t.Fatalf("key round trip failed: %v", err)
	}
	var sub Subscription
	sub.Endpoint = srv.URL + "/push/abc"
	sub.Keys.P256dh = b64.EncodeToString(ua.PublicKey().Bytes())
	sub.Keys.Auth = b64.EncodeToString(auth)

	s := &Sender{Keys: keys, Subject: "mailto:test@example.com", Client: srv.Client()}
	if err := s.Send(context.Background(), sub, []byte(`{"title":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if got := string(decrypt(t, ua, auth, gotBody)); got != `{"title":"hi"}` {
		t.Fatalf("decrypted %q", got)
	}
	if !strings.HasPrefix(gotAuth, "vapid t=") || !strings.Contains(gotAuth, "k="+keys.PublicString()) {
		t.Fatalf("bad authorization header %q", gotAuth)
	}
}

func TestSendGone(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	keys, _ := GenerateKeys()
	var sub Subscription
	sub.Endpoint = srv.URL
	sub.Keys.P256dh = b64.EncodeToString(ua.PublicKey().Bytes())
	sub.Keys.Auth = b64.EncodeToString(make([]byte, 16))
	err := (&Sender{Keys: keys, Client: srv.Client()}).Send(context.Background(), sub, []byte("x"))
	if err != ErrGone {
		t.Fatalf("expected ErrGone, got %v", err)
	}
}
