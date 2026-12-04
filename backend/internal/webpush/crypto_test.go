package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return b
}

// decrypt is the browser's side of encrypt.
func decrypt(t *testing.T, uaPrivate *ecdh.PrivateKey, authSecret, body []byte) []byte {
	t.Helper()
	if len(body) < 21 {
		t.Fatalf("body too short: %d", len(body))
	}
	salt := body[:16]
	if rs := binary.BigEndian.Uint32(body[16:20]); rs != recordSize {
		t.Fatalf("record size %d", rs)
	}
	idlen := int(body[20])
	asPublic := body[21 : 21+idlen]
	ciphertext := body[21+idlen:]
	asKey, err := ecdh.P256().NewPublicKey(asPublic)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := uaPrivate.ECDH(asKey)
	if err != nil {
		t.Fatal(err)
	}
	uaPublic := uaPrivate.PublicKey().Bytes()
	ikm, _ := hkdf.Key(sha256.New, shared, authSecret, "WebPush: info\x00"+string(uaPublic)+string(asPublic), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatalf("missing last-record delimiter")
	}
	return plain[:len(plain)-1]
}

// TestEncryptRFC8291 reproduces the example of RFC 8291 section 5 and
// Appendix A byte for byte.
func TestEncryptRFC8291(t *testing.T) {
	asPrivate, err := ecdh.P256().NewPrivateKey(b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	wantASPublic := b64(t, `BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIg
		Dll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8`)
	if !bytes.Equal(asPrivate.PublicKey().Bytes(), wantASPublic) {
		t.Fatal("as_public does not match as_private")
	}
	uaPublic := b64(t, `BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcx
		aOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4`)
	auth := b64(t, "BTBZMqHH6r4Tts7J_aSIgg")
	salt := b64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	plaintext := []byte("When I grow up, I want to be a watermelon")
	if !bytes.Equal(plaintext, b64(t, "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24")) {
		t.Fatal("plaintext does not match the RFC")
	}
	want := b64(t, `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
		mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT
		pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN`)

	got, err := encrypt(uaPublic, auth, plaintext, asPrivate, salt)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("encrypt:\n got %x\nwant %x", got, want)
	}

	// The receiver's private key from the RFC decrypts it.
	uaPrivate, err := ecdh.P256().NewPrivateKey(b64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatal(err)
	}
	if p := decrypt(t, uaPrivate, auth, got); !bytes.Equal(p, plaintext) {
		t.Fatalf("decrypt = %q", p)
	}
}

func TestEncryptRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, 100, MaxPayload} {
		uaPrivate, _ := ecdh.P256().GenerateKey(rand.Reader)
		asPrivate, _ := ecdh.P256().GenerateKey(rand.Reader)
		auth := make([]byte, 16)
		salt := make([]byte, 16)
		payload := make([]byte, n)
		rand.Read(auth)
		rand.Read(salt)
		rand.Read(payload)
		body, err := encrypt(uaPrivate.PublicKey().Bytes(), auth, payload, asPrivate, salt)
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		if len(body) > recordSize+86 {
			t.Fatalf("n=%d: body %d bytes exceeds one record", n, len(body))
		}
		if got := decrypt(t, uaPrivate, auth, body); !bytes.Equal(got, payload) {
			t.Fatalf("n=%d: round trip mismatch", n)
		}
	}
}

func TestEncryptRefuses(t *testing.T) {
	uaPrivate, _ := ecdh.P256().GenerateKey(rand.Reader)
	asPrivate, _ := ecdh.P256().GenerateKey(rand.Reader)
	x25519, _ := ecdh.X25519().GenerateKey(rand.Reader)
	ua := uaPrivate.PublicKey().Bytes()
	auth := make([]byte, 16)
	salt := make([]byte, 16)
	badPoint := bytes.Clone(ua)
	badPoint[64] ^= 1
	cases := map[string]struct {
		ua, auth, payload, salt []byte
		as                      *ecdh.PrivateKey
	}{
		"short auth":    {ua, auth[:15], nil, salt, asPrivate},
		"long salt":     {ua, auth, nil, append(bytes.Clone(salt), 0), asPrivate},
		"oversized":     {ua, auth, make([]byte, MaxPayload+1), salt, asPrivate},
		"not a point":   {badPoint, auth, nil, salt, asPrivate},
		"compressed":    {ua[:33], auth, nil, salt, asPrivate},
		"foreign curve": {ua, auth, nil, salt, x25519},
	}
	for name, c := range cases {
		if _, err := encrypt(c.ua, c.auth, c.payload, c.as, c.salt); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestSubscriptionValidate(t *testing.T) {
	uaPrivate, _ := ecdh.P256().GenerateKey(rand.Reader)
	ua := uaPrivate.PublicKey().Bytes()
	auth := make([]byte, 16)
	good := Subscription{
		Endpoint: "https://fcm.googleapis.com/fcm/send/abc",
		P256dh:   base64.RawURLEncoding.EncodeToString(ua),
		Auth:     base64.URLEncoding.EncodeToString(auth), // padded is accepted
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid subscription refused: %v", err)
	}
	padded := good
	padded.P256dh = base64.URLEncoding.EncodeToString(ua)
	if err := padded.Validate(); err != nil {
		t.Fatalf("padded p256dh refused: %v", err)
	}

	bad := map[string]func(*Subscription){
		"endpoint":       func(s *Subscription) { s.Endpoint = "https://example.com/x" },
		"p256dh base64":  func(s *Subscription) { s.P256dh = "!!" },
		"p256dh shape":   func(s *Subscription) { s.P256dh = base64.RawURLEncoding.EncodeToString(ua[:64]) },
		"auth base64":    func(s *Subscription) { s.Auth = "a+b/" },
		"auth too short": func(s *Subscription) { s.Auth = base64.RawURLEncoding.EncodeToString(auth[:8]) },
	}
	for name, mutate := range bad {
		s := good
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestValidTopic(t *testing.T) {
	for _, ok := range []string{"", "a", "chat-42_x", strings.Repeat("A", 32)} {
		if !validTopic(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{strings.Repeat("A", 33), "a b", "a.b", "a=", "ü"} {
		if validTopic(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestMustPanics(t *testing.T) {
	if got := must(7, nil); got != 7 {
		t.Fatalf("must = %d", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("must did not panic on an error")
		}
	}()
	must(0, errors.New("boom"))
}
