// Package redact blanks secrets in text bound for a log a reader may browse: bearer tokens, the userinfo of URLs and
// tokens with a known prefix (GitHub, Anthropic, sk- keys, Flow's own).
package redact

import "regexp"

// Mask stands in for every secret found.
const Mask = "[redacted]"

var (
	bearer   = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/\-]+=*`)
	userinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*://)[^\s/?#@:]*:[^\s/?#@]*@`)
	prefixed = regexp.MustCompile(`\b(?:ghp_|gho_|ghs_|ghu_|ghr_|github_pat_|sk-ant-)[A-Za-z0-9_\-]+`)
	// skKey is the sk- key shape of DeepSeek, OpenAI-style providers and Anthropic; the length keeps words like sk-x.
	skKey = regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{20,}`)
	// flowToken is Flow's API token shape only: flow_ and 32 random bytes as lowercase base32 without padding.
	// Identifiers that merely start with flow_ (__Host-flow_session) stay.
	flowToken = regexp.MustCompile(`\bflow_[a-z2-7]{52}\b`)
)

// String is s with every bearer token, URL userinfo (scheme and host kept) and prefixed token replaced by Mask.
func String(s string) string {
	s = userinfo.ReplaceAllString(s, "${1}"+Mask+"@")
	s = bearer.ReplaceAllLiteralString(s, Mask)
	s = flowToken.ReplaceAllLiteralString(s, Mask)
	s = skKey.ReplaceAllLiteralString(s, Mask)
	return prefixed.ReplaceAllLiteralString(s, Mask)
}
