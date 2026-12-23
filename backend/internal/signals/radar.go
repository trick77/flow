package signals

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// MaxPush is how large a push's body may be; anything over it is refused unread.
const MaxPush = 256 << 10

const (
	// maxKeyLength is how long the Idempotency-Key of a push may be.
	maxKeyLength = 200
	// findingMax is how long one of a finding's strings may be; urlMax its url (it carries the most).
	findingMax = 300
	urlMax     = 2000
	// textMax is how long Radar's explanation of a vulnerability may be (Radar clips its own at 600).
	textMax = 1000
	// triggerMax is how many triggers one finding may name.
	triggerMax = 20
	// tokenPrefixLen is how much of a made token is kept, to tell tokens apart.
	tokenPrefixLen = 12
	// tokenSecret is what a token starts with.
	tokenSecret = "flowsig_"
)

// repoRE is the repository name a finding may name: owner/name, of letters, digits, dots, underscores and dashes.
var repoRE = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

// checkFinding refuses a finding before it is stored: a string with a control character (a newline, a tab or any
// other of them would end up in a session's prompt), a string too long, too many triggers, a repository that is not
// owner/name. The field names the one that failed; who holds the hook token is not trusted to write prompts.
func checkFinding(f apitypes.RadarFinding) error {
	for _, c := range []struct {
		field, v string
		max      int
	}{
		{"repo", f.Repo, findingMax}, {"image", f.Image, findingMax}, {"product_id", f.ProductID, findingMax},
		{"vuln_id", f.VulnID, findingMax}, {"level", f.Level, findingMax}, {"ecosystem", f.Ecosystem, findingMax},
		{"package", f.Package, findingMax}, {"version", f.Version, findingMax}, {"fixed_in", f.FixedIn, findingMax},
		{"running", f.Running, findingMax}, {"url", f.URL, urlMax},
	} {
		if err := checkString(c.field, c.v, c.max); err != nil {
			return err
		}
	}
	for _, t := range f.Triggers {
		if err := checkString("triggers", t, findingMax); err != nil {
			return err
		}
	}
	if len(f.Triggers) > triggerMax {
		return apitypes.Invalid("triggers")
	}
	if !repoRE.MatchString(f.Repo) {
		return apitypes.Invalid("repo")
	}
	return nil
}

// checkText refuses an explanation before it is stored, by the rules of a finding's strings; one that names no
// vulnerability, says nothing or does not say when it was written (it would lose to any other) is refused too.
func checkText(t apitypes.RadarText) error {
	if t.VulnID == "" {
		return apitypes.Invalid("vuln_id")
	}
	if t.Plain == "" {
		return apitypes.Invalid("plain")
	}
	if t.WrittenAt.IsZero() {
		return apitypes.Invalid("written_at")
	}
	if err := checkString("vuln_id", t.VulnID, findingMax); err != nil {
		return err
	}
	return checkString("plain", t.Plain, textMax)
}

// checkString refuses a string with a control character (0x00-0x1f, 0x7f) or more than max characters.
func checkString(field, v string, max int) error {
	n := 0
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return apitypes.Invalid(field)
		}
		if n++; n > max {
			return apitypes.Invalid(field)
		}
	}
	return nil
}

// tokenEncoding is the alphabet of a token's random part: base32, no padding, lower case.
var tokenEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// CreateToken makes the bearer token the pusher sends, and replaces any earlier one at once. The answer holds it
// this once; only its sha256 hash and its first characters are kept.
func (s *Service) CreateToken(ctx context.Context) (apitypes.SignalToken, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return apitypes.SignalToken{}, err
	}
	secret := tokenSecret + strings.ToLower(tokenEncoding.EncodeToString(b[:]))
	if err := s.Store.SetToken(ctx, tokenHash(secret), secret[:tokenPrefixLen]); err != nil {
		return apitypes.SignalToken{}, err
	}
	return apitypes.SignalToken{Token: secret, TokenPrefix: secret[:tokenPrefixLen]}, nil
}

// tokenHash is the hex sha256 of a secret, the form it is stored and looked up in.
func tokenHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// bearer is the secret of an Authorization header, as the auth path reads it: "Bearer <secret>", "" for a header
// that is none.
func bearer(r *http.Request) string {
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	secret = strings.TrimSpace(secret)
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return secret
}

// holds reports whether secret is the pusher's token, compared with the stored hash in constant time. An empty
// stored hash matches nothing.
func holds(st Settings, secret string) bool {
	if st.TokenHash == "" || secret == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tokenHash(secret)), []byte(st.TokenHash)) == 1
}

// ReceiveRadarSignal implements httpapi.Signals: what Radar's hook posts. The route is public, so the handler
// checks its own bearer token first, then the inbound's switch, then the body: a wrong token is unauthenticated, a
// switched-off inbound forbidden, a body over MaxPush, JSON that does not parse, a schema other than 1, a missing
// or too long Idempotency-Key and a finding without a repository are invalid_request, each naming its field. The
// stored push answers 202 with no body, as does one whose key Flow has seen before. A store error is left as it is
// (a 5xx): the pusher retries every non-2xx for 72 hours, and a 202 would take the push as stored.
func (a *API) ReceiveRadarSignal(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := a.Service.Store.Settings(ctx)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !holds(st, bearer(r)) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeUnauthenticated, ""))
		return
	}
	if !st.Enabled {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeForbidden, ""))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxPush+1))
	if err != nil {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, err.Error()))
		return
	}
	if len(body) > MaxPush {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "body larger than 256 KiB"))
		return
	}
	// Unknown fields are ignored: the pusher may name more than this schema knows. Missing string fields are "".
	var push apitypes.RadarPush
	if err := json.Unmarshal(body, &push); err != nil {
		httpapi.WriteError(w, apitypes.Invalid("body"))
		return
	}
	if push.Schema != 1 {
		httpapi.WriteError(w, apitypes.Invalid("schema"))
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > maxKeyLength {
		httpapi.WriteError(w, apitypes.Invalid("Idempotency-Key"))
		return
	}
	for _, f := range push.Findings {
		if err := checkFinding(f); err != nil {
			httpapi.WriteError(w, err)
			return
		}
	}
	for _, t := range push.Texts {
		if err := checkText(t); err != nil {
			httpapi.WriteError(w, err)
			return
		}
	}
	if err := a.Service.Ingest(ctx, key, body, push); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
