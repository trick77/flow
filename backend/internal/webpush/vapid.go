package webpush

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	minSecret = 32
	jwtTTL    = 12 * time.Hour // RFC 8292 allows up to 24 h
	jwtHeader = `{"typ":"JWT","alg":"ES256"}`
)

// VAPID is the server's application server identity (RFC 8292).
type VAPID struct {
	key     *ecdsa.PrivateKey
	public  string // base64url, uncompressed point
	subject string
}

// DeriveVAPID derives the signing key from the server's secret, so no key file
// exists and every instance of one server has the same key. subject is the
// contact the push service sees: an https:// URL or a mailto: address.
//
// A changed secret orphans every subscription: they were made with the old
// public key. A browser subscribes again with the new key at its next visit.
func DeriveVAPID(secret []byte, subject string) (*VAPID, error) {
	return deriveVAPID(secret, subject, parseP256Scalar)
}

func parseP256Scalar(b []byte) (*ecdsa.PrivateKey, error) {
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), b)
}

// deriveVAPID takes the scalar parser as a parameter so a test can make every
// candidate invalid.
func deriveVAPID(secret []byte, subject string, parse func([]byte) (*ecdsa.PrivateKey, error)) (*VAPID, error) {
	if len(secret) < minSecret {
		return nil, errors.New("webpush: VAPID secret must be at least 32 bytes")
	}
	if !strings.HasPrefix(subject, "https://") && !strings.HasPrefix(subject, "mailto:") {
		return nil, errors.New("webpush: VAPID subject is neither an https:// URL nor a mailto: address")
	}
	// A scalar of zero or not below the curve order is practically impossible;
	// trying further candidates keeps the function total.
	for i := range 16 {
		scalar := must(hkdf.Key(sha256.New, secret, nil, "web push vapid "+strconv.Itoa(i), 32))
		key, err := parse(scalar)
		if err == nil {
			pub := must(key.PublicKey.Bytes())
			return &VAPID{key: key, public: base64.RawURLEncoding.EncodeToString(pub), subject: subject}, nil
		}
	}
	return nil, errors.New("webpush: no valid VAPID key derived from the secret")
}

// PublicKey returns the base64url uncompressed public key (65 bytes): the
// applicationServerKey a browser subscribes with.
func (v *VAPID) PublicKey() string {
	return v.public
}

// authorization returns the Authorization header value for a push request to
// endpoint: a signed ES256 JWT for the push service's origin plus the key.
func (v *VAPID) authorization(endpoint string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", errors.New("webpush: endpoint is not a URL")
	}
	claims := must(json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{u.Scheme + "://" + u.Host, now.Add(jwtTTL).Unix(), v.subject}))

	enc := base64.RawURLEncoding
	signed := enc.EncodeToString([]byte(jwtHeader)) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, digest[:])
	check(err)
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signed + "." + enc.EncodeToString(sig) + ", k=" + v.public, nil
}
