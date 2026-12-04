package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

// MaxPayload is the largest payload that fits one aes128gcm record of 4096
// bytes: the record also holds the 16-byte GCM tag and the 1-byte delimiter.
const MaxPayload = 4096 - 16 - 1

const (
	recordSize = 4096
	saltLen    = 16
	authLen    = 16
	keyLen     = 65 // uncompressed P-256 point
	maxTopic   = 32
)

// ErrGone reports that the push service says the subscription no longer
// exists; the caller should delete it.
var ErrGone = errors.New("webpush: subscription is gone")

// Subscription is what a browser's PushSubscription.toJSON() gives.
type Subscription struct {
	Endpoint string // the push service URL for this browser
	P256dh   string // base64url, the browser's P-256 public key, 65 bytes uncompressed
	Auth     string // base64url, 16 bytes
}

// Validate checks that the endpoint is an allowed push service URL and that
// both keys decode and have the right shape.
func (s Subscription) Validate() error {
	if err := ValidEndpoint(s.Endpoint); err != nil {
		return err
	}
	_, _, err := s.keys()
	return err
}

// keys decodes and checks the subscription's public key and auth secret.
func (s Subscription) keys() (uaPublic, auth []byte, err error) {
	uaPublic, err = decodeKey(s.P256dh)
	if err != nil {
		return nil, nil, errors.New("webpush: p256dh is not base64url")
	}
	if _, err := ecdh.P256().NewPublicKey(uaPublic); err != nil {
		return nil, nil, errors.New("webpush: p256dh is not an uncompressed P-256 point")
	}
	auth, err = decodeKey(s.Auth)
	if err != nil {
		return nil, nil, errors.New("webpush: auth is not base64url")
	}
	if len(auth) != authLen {
		return nil, nil, fmt.Errorf("webpush: auth is %d bytes, want %d", len(auth), authLen)
	}
	return uaPublic, auth, nil
}

// decodeKey decodes base64url with or without padding.
func decodeKey(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// Urgency is the RFC 8030 urgency of a message.
type Urgency string

// Urgencies a message can carry.
const (
	UrgencyNormal Urgency = "normal"
	UrgencyHigh   Urgency = "high"
)

// Message is one push message.
type Message struct {
	Payload []byte        // at most MaxPayload bytes
	TTL     time.Duration // 0 = 24 h
	Urgency Urgency       // "" = normal
	Topic   string        // optional; the push service keeps only the newest undelivered message of a topic
}

// validTopic reports whether t is at most 32 characters of the base64url
// alphabet (RFC 8030 section 5.4).
func validTopic(t string) bool {
	if len(t) > maxTopic {
		return false
	}
	for _, c := range t {
		ok := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// encrypt builds the aes128gcm body of RFC 8291 section 3.4 as one last
// record. asPrivate is the ephemeral key and salt the 16 random bytes; both
// are parameters so a test can pin them.
func encrypt(uaPublic, authSecret, payload []byte, asPrivate *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(authSecret) != authLen {
		return nil, fmt.Errorf("webpush: auth secret is %d bytes, want %d", len(authSecret), authLen)
	}
	if len(salt) != saltLen {
		return nil, fmt.Errorf("webpush: salt is %d bytes, want %d", len(salt), saltLen)
	}
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("webpush: payload is %d bytes, at most %d fit", len(payload), MaxPayload)
	}
	uaKey, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, errors.New("webpush: browser key is not an uncompressed P-256 point")
	}
	shared, err := asPrivate.ECDH(uaKey)
	if err != nil {
		return nil, errors.New("webpush: ephemeral key is not a P-256 key")
	}
	asPublic := asPrivate.PublicKey().Bytes()

	info := "WebPush: info\x00" + string(uaPublic) + string(asPublic)
	ikm := must(hkdf.Key(sha256.New, shared, authSecret, info, 32))
	cek := must(hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16))
	nonce := must(hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12))
	gcm := must(cipher.NewGCM(must(aes.NewCipher(cek))))

	out := make([]byte, 0, saltLen+4+1+len(asPublic)+len(payload)+1+gcm.Overhead())
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, keyLen) // asPublic is P-256: ECDH above refuses any other curve
	out = append(out, asPublic...)
	plain := append(append(make([]byte, 0, len(payload)+1), payload...), 0x02)
	return gcm.Seal(out, nonce, plain, nil), nil
}

// must unwraps a result whose error cannot occur with the inputs this
// package passes (fixed key and output lengths, a valid curve key).
func must[T any](v T, err error) T {
	check(err)
	return v
}

// check panics on an error that cannot occur; see must.
func check(err error) {
	if err != nil {
		panic("webpush: " + err.Error())
	}
}
