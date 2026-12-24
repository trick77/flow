// Package apitokens holds the owner's read-only API tokens: a client without the session cookie (an agent on another
// machine) sends one as "Authorization: Bearer flow_…" and may read the routes the spec marks apiToken, GET only. The
// auth guard checks them (auth.Tokens); this package creates, lists, revokes and verifies them.
package apitokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

// SecretPrefix starts every secret, so a leaked one is recognisable (redact matches flow_[a-z2-7]{52}).
const SecretPrefix = "flow_"

// PrefixLen is how much of a secret is kept in the clear: SecretPrefix and 4 more characters.
const PrefixLen = 9

// MaxName caps a token's name, in characters after trimming.
const MaxName = 64

// touchEvery throttles last_used_at: an agent polling the log must not write on every request.
const touchEvery = time.Minute

var (
	// ErrNotFound is the Store's answer for a missing row.
	ErrNotFound = errors.New("apitokens: not found")
	// ErrUnknown is Verify's answer for a secret no token has.
	ErrUnknown = errors.New("apitokens: unknown token")
	// ErrExpired is Verify's answer for a token past its expiry.
	ErrExpired = errors.New("apitokens: token expired")
)

// Store keeps the tokens.
type Store interface {
	Insert(ctx context.Context, t Token) error
	// List is every token, newest first.
	List(ctx context.Context) ([]Token, error)
	// ByHash is the token with that hash, ErrNotFound for none.
	ByHash(ctx context.Context, hash string) (Token, error)
	Touch(ctx context.Context, id string, at time.Time) error
	// Delete removes one, ErrNotFound when there is none.
	Delete(ctx context.Context, id string) error
}

// Service creates and verifies tokens.
type Service struct {
	Store Store
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Log takes records about tokens; nil is slog's default.
	Log *slog.Logger
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// hash is the hex sha256 of a secret, the form it is stored and looked up in.
func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Create makes a token named name that expires after ttl (0: never) and returns it with its secret; the secret is
// not kept, only its hash.
func (s *Service) Create(ctx context.Context, name string, ttl time.Duration) (Token, string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxName {
		return Token{}, "", apitypes.Invalid("name")
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Token{}, "", err
	}
	secret := SecretPrefix + strings.ToLower(encoding.EncodeToString(b[:]))
	now := s.now().UTC().Truncate(time.Millisecond)
	t := Token{ID: store.NewID(), Name: name, Hash: hash(secret), Prefix: secret[:PrefixLen], CreatedAt: now}
	if ttl > 0 {
		exp := now.Add(ttl)
		t.ExpiresAt = &exp
	}
	if err := s.Store.Insert(ctx, t); err != nil {
		return Token{}, "", err
	}
	s.log().Info("api token created", "id", t.ID, "name", t.Name, "prefix", t.Prefix)
	return t, secret, nil
}

// List is every token, newest first.
func (s *Service) List(ctx context.Context) ([]Token, error) { return s.Store.List(ctx) }

// Delete revokes a token; not_found when there is none.
func (s *Service) Delete(ctx context.Context, id string) error {
	err := s.Store.Delete(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err == nil {
		s.log().Info("api token revoked", "id", id)
	}
	return err
}

// Verify is the token whose secret is plaintext: ErrUnknown for none, ErrExpired for one past its expiry. An admitted
// one gets last_used_at, at most once a minute.
func (s *Service) Verify(ctx context.Context, plaintext string) (Token, error) {
	// The lookup compares two sha256 hashes for equality in SQL. That needs no constant-time step: a timing
	// difference could at most reveal a prefix of the stored hash, and learning one does not help to find a secret
	// that hashes to it.
	t, err := s.Store.ByHash(ctx, hash(plaintext))
	if errors.Is(err, ErrNotFound) {
		return Token{}, ErrUnknown
	}
	if err != nil {
		return Token{}, err
	}
	now := s.now()
	if t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		return Token{}, ErrExpired
	}
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) >= touchEvery {
		if err := s.Store.Touch(ctx, t.ID, now); err != nil {
			// The request is admitted anyway: a missed timestamp costs nothing.
			s.log().Warn("recording an api token's use failed", "id", t.ID, logging.Err(err))
		} else {
			at := now.UTC().Truncate(time.Millisecond)
			t.LastUsedAt = &at
		}
	}
	return t, nil
}
