package webpush

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"
)

func testSecret(b byte) []byte {
	return bytes.Repeat([]byte{b}, 32)
}

func TestDeriveVAPID(t *testing.T) {
	a, err := DeriveVAPID(testSecret(1), "mailto:ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	a2, err := DeriveVAPID(testSecret(1), "https://flow.example.com")
	if err != nil {
		t.Fatal(err)
	}
	b, err := DeriveVAPID(testSecret(2), "mailto:ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if a.PublicKey() != a2.PublicKey() {
		t.Error("same secret gave different keys")
	}
	if a.PublicKey() == b.PublicKey() {
		t.Error("different secrets gave the same key")
	}
	pub, err := base64.RawURLEncoding.DecodeString(a.PublicKey())
	if err != nil || len(pub) != 65 || pub[0] != 0x04 {
		t.Fatalf("public key not 65 bytes uncompressed: %d %v", len(pub), err)
	}

	if _, err := DeriveVAPID(testSecret(1)[:31], "mailto:ops@example.com"); err == nil {
		t.Error("short secret accepted")
	}
	for _, s := range []string{"", "http://flow.example.com", "ops@example.com"} {
		if _, err := DeriveVAPID(testSecret(1), s); err == nil {
			t.Errorf("subject %q accepted", s)
		}
	}
}

func TestDeriveVAPIDNoValidScalar(t *testing.T) {
	calls := 0
	_, err := deriveVAPID(testSecret(1), "mailto:ops@example.com", func([]byte) (*ecdsa.PrivateKey, error) {
		calls++
		return nil, errors.New("invalid scalar")
	})
	if err == nil {
		t.Fatal("no error when every candidate is invalid")
	}
	if calls != 16 {
		t.Fatalf("tried %d candidates, want 16", calls)
	}
}

func TestAuthorization(t *testing.T) {
	v, err := DeriveVAPID(testSecret(3), "mailto:ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	h, err := v.authorization("https://fcm.googleapis.com/fcm/send/secret-path", now)
	if err != nil {
		t.Fatal(err)
	}
	rest, ok := strings.CutPrefix(h, "vapid t=")
	if !ok {
		t.Fatalf("header %q", h)
	}
	jwt, k, ok := strings.Cut(rest, ", k=")
	if !ok || k != v.PublicKey() {
		t.Fatalf("k = %q, want %q", k, v.PublicKey())
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt has %d parts", len(parts))
	}
	enc := base64.RawURLEncoding
	header, _ := enc.DecodeString(parts[0])
	if string(header) != `{"typ":"JWT","alg":"ES256"}` {
		t.Errorf("header %s", header)
	}
	rawClaims, _ := enc.DecodeString(parts[1])
	var claims map[string]any
	if err := json.Unmarshal(rawClaims, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["aud"] != "https://fcm.googleapis.com" {
		t.Errorf("aud %v", claims["aud"])
	}
	if claims["exp"] != float64(now.Add(12*time.Hour).Unix()) {
		t.Errorf("exp %v", claims["exp"])
	}
	if claims["sub"] != "mailto:ops@example.com" {
		t.Errorf("sub %v", claims["sub"])
	}
	if len(claims) != 3 {
		t.Errorf("claims %v", claims)
	}

	sig, err := enc.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("signature %d bytes, %v", len(sig), err)
	}
	pubBytes, _ := enc.DecodeString(k)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubBytes)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		t.Fatal("signature does not verify")
	}
	if strings.Contains(jwt, "=") || strings.Contains(k, "=") {
		t.Error("padding in JWT")
	}

	if _, err := v.authorization("https://x/%zz", now); err == nil {
		t.Error("bad URL accepted")
	}
}
