package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	sendTimeout = 15 * time.Second
	defaultTTL  = 24 * time.Hour
	maxBody     = 4 << 10 // read at most this much of any answer
	maxBodyErr  = 512     // quote at most this much of it in an error
)

// Sender delivers messages to push services, signed with one VAPID key.
type Sender struct {
	vapid *VAPID
	// client and checkEndpoint are fields so a test in this package can point
	// the sender at a local TLS server.
	client        *http.Client
	checkEndpoint func(string) error
}

// NewSender returns a Sender signing with v. Its HTTP client never follows a
// redirect: the target would leave the allowed push service hosts.
func NewSender(v *VAPID) *Sender {
	return &Sender{
		vapid: v,
		client: &http.Client{
			Timeout: sendTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		checkEndpoint: ValidEndpoint,
	}
}

// PublicKey returns the applicationServerKey a browser subscribes with.
func (s *Sender) PublicKey() string {
	return s.vapid.PublicKey()
}

// Send encrypts msg for sub and posts it to sub's push service once, without
// retry. It returns ErrGone when the push service says the subscription no
// longer exists. Errors name the push service's host, never the endpoint's
// path, the payload or a key.
func (s *Sender) Send(ctx context.Context, sub Subscription, msg Message) error {
	if err := s.checkEndpoint(sub.Endpoint); err != nil {
		return err
	}
	uaPublic, auth, err := sub.keys()
	if err != nil {
		return err
	}
	urgency := msg.Urgency
	if urgency == "" {
		urgency = UrgencyNormal
	}
	if urgency != UrgencyNormal && urgency != UrgencyHigh {
		return fmt.Errorf("webpush: unknown urgency %q", urgency)
	}
	if !validTopic(msg.Topic) {
		return errors.New("webpush: topic must be at most 32 base64url characters")
	}
	ttl := msg.TTL
	if ttl == 0 {
		ttl = defaultTTL
	}
	if ttl < 0 {
		return errors.New("webpush: negative TTL")
	}
	authz, err := s.vapid.authorization(sub.Endpoint, time.Now())
	if err != nil {
		return err
	}

	ephemeral := must(ecdh.P256().GenerateKey(rand.Reader))
	salt := make([]byte, saltLen)
	must(rand.Read(salt))
	body, err := encrypt(uaPublic, auth, msg.Payload, ephemeral, salt)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("webpush: cannot build the push request")
	}
	host := req.URL.Host
	req.Header.Set("Authorization", authz)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.FormatInt(int64(ttl/time.Second), 10))
	req.Header.Set("Urgency", string(urgency))
	if msg.Topic != "" {
		req.Header.Set("Topic", msg.Topic)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		// url.Error quotes the whole endpoint; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("webpush: post to %s: %w", host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))

	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	}
	if len(answer) > maxBodyErr {
		answer = answer[:maxBodyErr]
	}
	return fmt.Errorf("webpush: push service %s answered %s: %q", host, resp.Status, answer)
}
