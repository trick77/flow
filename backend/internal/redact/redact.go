// Package redact blanks secrets in text bound for a log a reader may browse: bearer tokens, Basic credentials,
// X-Api-Key values, the userinfo of URLs, JWTs and tokens with a known prefix (GitHub, Anthropic, sk- keys, Flow's own).
package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/trick77/ship/kit/logging"
)

// Mask stands in for every secret found.
const Mask = "[redacted]"

const (
	// start is where a token may begin: at a word boundary, or right behind a JSON escape, whose last character is a
	// word character too (\nghp_…). It is a group, the escape is kept.
	start = `(\\(?:[bfnrt]|u[0-9A-Fa-f]{4})|\b)`
	// headerSep stands between a header's name and its value: the text of a request, JSON (encoded twice too), or a
	// JSON list of values.
	headerSep = `(?:\\*["'])?[ \t]*[:=][ \t]*(?:\[?\\*["'])?`
)

var (
	bearer   = regexp.MustCompile(start + `(?i:bearer)\s+[A-Za-z0-9._~+/\-]+=*`)
	userinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*://)[^\s/?#@:]*:[^\s/?#@]*@`)
	// userOnly is userinfo without a colon: in a web URL a token, in others (ssh://git@host) a mere user name.
	userOnly = regexp.MustCompile(`((?i:https?)://)[A-Za-z0-9._~%!$&*+=\-]+@`)
	prefixed = regexp.MustCompile(start + `(?:ghp_|gho_|ghs_|ghu_|ghr_|github_pat_|sk-ant-)[A-Za-z0-9_\-]+`)
	// skKey is the sk- key shape of DeepSeek, OpenAI-style providers and Anthropic; the length keeps words like sk-x.
	skKey = regexp.MustCompile(start + `sk-[A-Za-z0-9_\-]{20,}`)
	// flowToken is the shape of Flow's API and signal tokens only: flow_ or flowsig_ and 32 random bytes as lowercase
	// base32 without padding. Identifiers that merely start with flow_ (__Host-flow_session) stay.
	flowToken = regexp.MustCompile(start + `flow(?:sig)?_[a-z2-7]{52}\b`)
	jwt       = regexp.MustCompile(start + `eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]*`)
	basicAuth = regexp.MustCompile(`((?i:authorization)` + headerSep + `\[?)(?i:basic)\s+[A-Za-z0-9+/_\-]+=*`)
	// basicWord may be prose ("basic authentication"): isBasic decides.
	basicWord = regexp.MustCompile(start + `(?i:basic)\s+([A-Za-z0-9+/]+)=*`)
	// apiKey's value: quoted, up to the quote that closes it, a JSON string's escaped quotes too; else as a header has
	// it, up to a blank or a quote, without the separators it ends in. It may stand in brackets, as Go prints a header;
	// a Mask there matches as a whole.
	apiKey = regexp.MustCompile(
		`(` + apiKeyName + `\[?")` + quotedStart + `(?:[^"\\\r\n]|\\.)*(")` +
			`|(` + apiKeyName + `\[?')` + quotedStart + `(?:[^'\\\r\n]|\\.)*(')` +
			`|(` + apiKeyName + `\[?\\+["'])` + quotedStart + `(?:[^"'\\\r\n]|\\+[^"'\\\r\n])*(\\+["'])` +
			`|((?i:x-api-key)` + headerSep + `)(?:\[` + headerValue + `(?: ` + headerValue + `)*\](?:` + valueSep + `*` +
			headerValue + `)?|[(\[{<]*` + headerValue + `)`)
)

const (
	apiKeyName = `(?i:x-api-key)(?:\\*["'])?[ \t]*[:=][ \t]*`
	// quotedStart is the first character of a quoted value: behind a quote that closes a name there is none.
	quotedStart = `[^\s"'\\,;)\]}>]`
	valueSep    = `[,;()\[\]{}<>]`
	valueChars  = `[^\s"'\\,;()\[\]{}<>]+`
	// headerValue is an unquoted value: separators in it count as its own while more of it follows.
	headerValue = valueChars + `(?:` + valueSep + `+` + valueChars + `)*`
)

// String is s with every bearer token, Basic credential, X-Api-Key value, URL userinfo (scheme and host kept), JWT
// and prefixed token replaced by Mask. What kit's redaction masks on stderr is masked here too.
func String(s string) string {
	s = logging.Redact(s)
	s = userinfo.ReplaceAllString(s, "${1}"+Mask+"@")
	s = userOnly.ReplaceAllString(s, "${1}"+Mask+"@")
	s = basicAuth.ReplaceAllString(s, "${1}"+Mask)
	s = apiKey.ReplaceAllString(s, "${1}${3}${5}${7}"+Mask+"${2}${4}${6}") // of one alternative, the others' are empty
	for _, re := range []*regexp.Regexp{bearer, flowToken, skKey, prefixed, jwt} {
		s = re.ReplaceAllString(s, "${1}"+Mask)
	}
	return basicWord.ReplaceAllStringFunc(s, func(m string) string {
		if g := basicWord.FindStringSubmatch(m); isBasic(g[2]) {
			return g[1] + Mask
		}
		return m
	})
}

// isBasic reports whether b64, base64 without padding, is a Basic credential: text with the colon behind the user.
func isBasic(b64 string) bool {
	b, _ := base64.RawStdEncoding.DecodeString(b64) // of a cut value, what decodes
	return bytes.IndexByte(b, ':') >= 0 && utf8.Valid(b) && !bytes.ContainsFunc(b, unicode.IsControl)
}

const (
	// MinLen is the shortest value masked: len(Mask), so the mask is not longer than what it replaces. Re-quoting a
	// masked JSON string can still add bytes for raw U+2028/U+2029 and invalid UTF-8.
	MinLen = 10
	// MinLine is the shortest line of key material (base64, hex and the like) that a value of several lines adds as
	// a part of its own.
	MinLine = 20
	// MaxHold is the most a Stream holds back.
	MaxHold = 512
	// maxParts caps the parts one Add puts into the set, the whole value included.
	maxParts = 256
	// minProbe is the shortest probe worth a search; a value without one sends every payload down the slow path.
	minProbe = 4
	// gramLen is the length of the probe prefix the fast path looks up per payload position.
	gramLen = 8
	// gramBits is the size of the bit filter in front of the gram map.
	gramBits = 1 << 16
)

// shape is a token shape Values masks wherever it stands, no word boundary needed. The regexp runs only when one of
// its literals occurs: a literal search is far cheaper than a regexp scan. The literals are the shape's prefixes.
type shape struct {
	lits  []string
	blits [][]byte
	re    *regexp.Regexp
}

func newShape(re string, lits ...string) shape {
	s := shape{lits: lits, re: regexp.MustCompile(re)}
	for _, l := range lits {
		s.blits = append(s.blits, []byte(l))
	}
	return s
}

var shapes = []shape{
	newShape(`gh[pousr]_[A-Za-z0-9]{36,}`, "ghp_", "gho_", "ghu_", "ghs_", "ghr_"),
	newShape(`github_pat_[A-Za-z0-9_]{60,}`, "github_pat_"),
	// An sk- key holds a run of 20 letters and digits; a hyphenated name that merely starts with sk- does not.
	newShape(`sk-[A-Za-z0-9_\-]*[A-Za-z0-9]{20,}[A-Za-z0-9_\-]*`, "sk-"),
	newShape(`flow_[a-z2-7]{52}`, "flow_"),
	newShape(`flowsig_[a-z2-7]{52}`, "flowsig_"),
}

// keyLine is a line of key material, given a letter and a digit too.
var keyLine = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{` + strconv.Itoa(MinLine) + `,}$`)

// Values is a set of secret values known by their exact bytes. The zero value is ready; a nil *Values holds none.
// Safe for concurrent use.
type Values struct {
	mu sync.Mutex // serialises Add
	// snap is replaced, never changed in place, so Mask works on a snapshot without a lock.
	snap atomic.Pointer[snapshot]
}

type snapshot struct {
	set   []entry // longest value first
	blind bool    // some value has no probe
	short [][]byte
	// grams maps the first gramLen bytes of each longer probe to the probes starting with them; bits filters
	// positions before the map lookup.
	grams map[uint64][][]byte
	bits  [gramBits / 64]uint64
}

type entry struct {
	value string
	// forms are the value and its distinct JSON-escaped bodies, longest first: an escaped form goes before the value
	// it holds, so masking leaves no stray backslash behind.
	forms []string
	// probe is the value's longest run of bytes no JSON encoder escapes; nil when under minProbe.
	probe []byte
}

// Add puts value into the set, trimmed of surrounding white space. A trimmed value under MinLen bytes is ignored.
// A value of several lines also adds its key-material lines (a PEM body): MinLine bytes or more of base64 or hex,
// with a letter and a digit. Other lines of such a value are masked only as part of the whole value. One call adds
// at most maxParts parts, the whole value included.
func (v *Values) Add(value []byte) {
	value = bytes.TrimSpace(value)
	if len(value) < MinLen {
		return
	}
	vals := parts(value)
	v.mu.Lock()
	defer v.mu.Unlock()
	var set []entry
	if old := v.snap.Load(); old != nil {
		set = slices.Clone(old.set)
	}
	for _, val := range vals {
		if !slices.ContainsFunc(set, func(e entry) bool { return e.value == val }) {
			set = append(set, newEntry(val))
		}
	}
	slices.SortStableFunc(set, func(a, b entry) int { return len(b.value) - len(a.value) })
	v.snap.Store(newSnapshot(set))
}

// parts is value followed by its key-material lines, at most maxParts in all.
func parts(value []byte) []string {
	out := []string{string(value)}
	if bytes.IndexByte(value, '\n') < 0 {
		return out
	}
	for line := range bytes.SplitSeq(value, []byte("\n")) {
		if len(out) >= maxParts {
			break
		}
		if line = bytes.TrimSpace(line); keyLine.Match(line) && letterAndDigit(line) {
			out = append(out, string(line))
		}
	}
	return out
}

func letterAndDigit(b []byte) bool {
	letter, digit := false, false
	for _, c := range b {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
			letter = true
		case '0' <= c && c <= '9':
			digit = true
		}
	}
	return letter && digit
}

func newEntry(val string) entry {
	e := entry{value: val, forms: []string{val}, probe: probe(val)}
	for _, html := range []bool{true, false} {
		if body := quote(val, html); !slices.Contains(e.forms, body[1:len(body)-1]) {
			e.forms = append(e.forms, body[1:len(body)-1])
		}
	}
	slices.SortStableFunc(e.forms, func(a, b string) int { return len(b) - len(a) })
	return e
}

func newSnapshot(set []entry) *snapshot {
	s := &snapshot{set: set, grams: map[uint64][][]byte{}}
	for _, e := range set {
		switch {
		case e.probe == nil:
			s.blind = true
		case len(e.probe) < gramLen:
			s.short = append(s.short, e.probe)
		default:
			g := binary.LittleEndian.Uint64(e.probe)
			s.grams[g] = append(s.grams[g], e.probe)
			h := gramHash(g)
			s.bits[h/64] |= 1 << (h % 64)
		}
	}
	return s
}

func gramHash(g uint64) uint64 {
	return g * 0x9E3779B97F4A7C15 >> (64 - 16)
}

// probe is the longest run of bytes in val that no JSON encoder escapes, nil when under minProbe.
func probe(val string) []byte {
	best, start := "", 0
	for i := 0; i <= len(val); i++ {
		if i < len(val) && plain(val[i]) {
			continue
		}
		if i-start > len(best) {
			best = val[start:i]
		}
		start = i + 1
	}
	if len(best) < minProbe {
		return nil
	}
	return []byte(best)
}

// plain reports a byte no JSON encoder escapes; / is out, JSON allows \/.
func plain(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-_.~+=:@%,;!*()[]{}|^$#? ", c) >= 0
}

// quote is s as a JSON string, quotes included, without the encoder's trailing newline.
func quote(s string, html bool) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(html)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}

func (v *Values) load() *snapshot {
	if v == nil {
		return nil
	}
	return v.snap.Load()
}

func (s *snapshot) entries() []entry {
	if s == nil {
		return nil
	}
	return s.set
}

// Mask returns payload, one JSON value, with every known value and every token-shaped string inside its JSON string
// values replaced by Mask; object keys stay. It returns payload itself (same backing array) when nothing matched or
// payload is not valid JSON.
func (v *Values) Mask(payload []byte) []byte { return v.MaskFields(payload, nil) }

// MaskFields is Mask that leaves alone every string that is the value of a key for which keep reports true, or an
// element of an array that is such a key's value. A nil keep keeps nothing. Below a key in free, whose value is
// another program's JSON, keep does not count.
func (v *Values) MaskFields(payload []byte, keep func(key string) bool, free ...string) []byte {
	s := v.load()
	if (s == nil || !s.blind) && !rawShapeHit(payload) && !s.probeHit(payload) {
		return payload
	}
	if !json.Valid(payload) {
		return payload
	}
	set := s.entries()
	// stack holds per open container the key its strings belong to: an object's current key, or for an array the
	// key it is the value of. free is set below a key in free.
	type frame struct {
		obj  bool
		key  string
		free bool
	}
	var stack []frame
	owner := func() frame {
		if len(stack) == 0 {
			return frame{}
		}
		return stack[len(stack)-1]
	}
	below := func(f frame) bool { return f.free || slices.Contains(free, f.key) }
	var out []byte
	last := 0
	for i := 0; i < len(payload); i++ {
		switch payload[i] {
		case '{':
			stack = append(stack, frame{obj: true, free: below(owner())})
		case '[':
			stack = append(stack, frame{key: owner().key, free: below(owner())})
		case '}', ']':
			stack = stack[:len(stack)-1]
		case '"':
			end := stringEnd(payload, i)
			tok := payload[i:end]
			switch {
			case isKey(payload, end):
				if keep != nil {
					stack[len(stack)-1].key = keyString(tok)
				}
			case keep == nil || owner().free || !keep(owner().key):
				if q, ok := maskToken(set, tok); ok {
					out = append(out, payload[last:i]...)
					out = append(out, q...)
					last = end
				}
			}
			i = end - 1
		}
	}
	if out == nil {
		return payload
	}
	return append(out, payload[last:]...)
}

// isKey reports whether the string ending at end is an object key: a colon follows.
func isKey(payload []byte, end int) bool {
	for _, c := range payload[end:] {
		switch c {
		case ' ', '\t', '\n', '\r':
			continue
		case ':':
			return true
		}
		return false
	}
	return false
}

func keyString(tok []byte) string {
	if bytes.IndexByte(tok, '\\') < 0 {
		return string(tok[1 : len(tok)-1])
	}
	var s string
	_ = json.Unmarshal(tok, &s) // tok is a valid JSON string
	return s
}

func rawShapeHit(payload []byte) bool {
	for _, sh := range shapes {
		if slices.ContainsFunc(sh.blits, func(l []byte) bool { return bytes.Contains(payload, l) }) &&
			sh.re.Match(payload) {
			return true
		}
	}
	return false
}

// probeHit reports whether some probe occurs in payload: short probes by search, the others by one pass over the
// payload's gramLen-byte windows, so the cost does not grow with the set.
func (s *snapshot) probeHit(payload []byte) bool {
	if s == nil {
		return false
	}
	for _, p := range s.short {
		if bytes.Contains(payload, p) {
			return true
		}
	}
	if len(s.grams) == 0 {
		return false
	}
	for i := 0; i+gramLen <= len(payload); i++ {
		g := binary.LittleEndian.Uint64(payload[i:])
		if h := gramHash(g); s.bits[h/64]&(1<<(h%64)) == 0 {
			continue
		}
		for _, p := range s.grams[g] {
			if bytes.HasPrefix(payload[i:], p) {
				return true
			}
		}
	}
	return false
}

// stringEnd is the index right after the closing quote of the JSON string opening at i; payload is valid JSON.
func stringEnd(payload []byte, i int) int {
	j := i + 1
	for payload[j] != '"' {
		if payload[j] == '\\' {
			j++
		}
		j++
	}
	return j + 1
}

// maskToken masks the JSON string tok and re-quotes it without HTML escaping; ok is false when nothing changed.
func maskToken(set []entry, tok []byte) (string, bool) {
	var s string
	if json.Unmarshal(tok, &s) != nil {
		return "", false
	}
	m := maskText(set, s)
	if m == s {
		return "", false
	}
	return quote(m, false), true
}

// maskText is s with every form of every value, longest value first, and every token shape replaced by Mask.
func maskText(set []entry, s string) string {
	for _, e := range set {
		for _, f := range e.forms {
			s = strings.ReplaceAll(s, f, Mask)
		}
	}
	for _, sh := range shapes {
		if sh.in(s) && sh.re.MatchString(s) {
			s = sh.re.ReplaceAllLiteralString(s, Mask)
		}
	}
	return s
}

func (sh shape) in(s string) bool {
	return slices.ContainsFunc(sh.lits, func(l string) bool { return strings.Contains(s, l) })
}

// Stream masks one text that arrives in pieces (an assistant block's deltas). Not safe for concurrent use.
type Stream struct {
	v *Values
	// pending is the text not yet returned.
	pending string
}

// Stream starts a masked stream over v's values (those added later count too) and the token shapes.
func (v *Values) Stream() *Stream { return &Stream{v: v} }

// Write takes the next piece and returns the masked text that can be shown now. Text that may still turn out to
// be the start of a known value or a token is held back and comes out, masked or not, with a later piece.
func (s *Stream) Write(piece string) string {
	s.pending += piece
	p := s.pending
	set := s.v.load().entries()
	floor := max(0, len(p)-MaxHold)
	hold := tokenTail(p)
	for _, e := range set {
		hold = min(hold, overlap(p, e.value, floor))
	}
	hold = uncut(set, p, max(hold, floor))
	s.pending = p[hold:]
	return maskText(set, p[:hold])
}

// overlap is the index in p where the longest proper prefix of val that ends p starts, len(p) when none; it looks
// no further back than from.
func overlap(p, val string, from int) int {
	for i := max(from, len(p)-len(val)+1); i < len(p); i++ {
		j := strings.IndexByte(p[i:], val[0])
		if j < 0 {
			break
		}
		if i += j; strings.HasPrefix(val, p[i:]) {
			return i
		}
	}
	return len(p)
}

// tokenTail is the index in p from which the rest may still grow into a token: the first shape prefix in the
// trailing run of token bytes, or a tail that may grow into a shape prefix; len(p) when none.
func tokenTail(p string) int {
	r := len(p)
	for r > 0 && tokenByte(p[r-1]) {
		r--
	}
	hold := len(p)
	for _, sh := range shapes {
		for _, pre := range sh.lits {
			if i := strings.Index(p[r:], pre); i >= 0 {
				hold = min(hold, r+i)
			}
			for k := len(pre) - 1; k >= 1; k-- {
				if strings.HasSuffix(p, pre[:k]) {
					hold = min(hold, len(p)-k)
					break
				}
			}
		}
	}
	return hold
}

func tokenByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-'
}

// uncut moves hold past every complete value form or token in p that it would cut, so the released text masks it.
func uncut(set []entry, p string, hold int) int {
	for moved := true; moved && hold < len(p); {
		moved = false
		for _, e := range set {
			for _, f := range e.forms {
				lo, hi := max(0, hold-len(f)+1), min(len(p), hold+len(f)-1)
				if lo >= hi {
					continue
				}
				if i := strings.Index(p[lo:hi], f); i >= 0 {
					hold, moved = lo+i+len(f), true
				}
			}
		}
		for _, sh := range shapes {
			if !sh.in(p) {
				continue
			}
			for _, m := range sh.re.FindAllStringIndex(p, -1) {
				if m[0] < hold && hold < m[1] {
					hold, moved = m[1], true
				}
			}
		}
	}
	return hold
}
