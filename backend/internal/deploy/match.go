package deploy

import "strings"

// Matches reports whether image (a ref like ghcr.io/Owner/Repo-agent:1.2@sha256:…) is published from one of repos
// ("owner/name"). True when the ref's repository, lower-cased, without tag and digest, equals ghcr.io/<owner>/<name>
// or starts with ghcr.io/<owner>/<name>- (ship names a repo's extra images <repo><-suffix>).
func Matches(image string, repos []string) bool {
	ref := strings.ToLower(strings.TrimSpace(image))
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		ref = ref[:i]
	}
	// A colon after the last slash is the tag; one before it is a registry port.
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		ref = ref[:i]
	}
	for _, r := range repos {
		r = strings.ToLower(strings.TrimSpace(r))
		if strings.Count(r, "/") != 1 || strings.HasPrefix(r, "/") || strings.HasSuffix(r, "/") {
			continue
		}
		want := "ghcr.io/" + r
		if ref == want || strings.HasPrefix(ref, want+"-") {
			return true
		}
	}
	return false
}
