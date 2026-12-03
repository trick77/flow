// Package redact blanks secrets in text bound for a log a reader may browse: bearer tokens, the userinfo of URLs and
// tokens with a known prefix (GitHub, Anthropic, Flow's own).
package redact

import "regexp"

// Mask stands in for every secret found.
const Mask = "[redacted]"

var (
	bearer   = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/\-]+=*`)
	userinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*://)[^\s/?#@:]*:[^\s/?#@]*@`)
	prefixed = regexp.MustCompile(`\b(?:ghp_|gho_|ghs_|ghu_|ghr_|github_pat_|sk-ant-|flow_)[A-Za-z0-9_\-]+`)
)

// String is s with every bearer token, URL userinfo (scheme and host kept) and prefixed token replaced by Mask.
func String(s string) string {
	s = userinfo.ReplaceAllString(s, "${1}"+Mask+"@")
	s = bearer.ReplaceAllLiteralString(s, Mask)
	return prefixed.ReplaceAllLiteralString(s, Mask)
}
