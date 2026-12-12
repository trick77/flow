package deploy

import (
	"slices"
	"strings"
)

// imageRepo is an image ref's repository, lower-cased, without tag and digest.
func imageRepo(image string) string {
	ref := strings.ToLower(strings.TrimSpace(image))
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		ref = ref[:i]
	}
	// A colon after the last slash is the tag; one before it is a registry port.
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		ref = ref[:i]
	}
	return ref
}

// matchLen is the length of repo ("owner/name") when the image repository ref is published from it: it equals
// ghcr.io/<owner>/<name> or starts with ghcr.io/<owner>/<name>- (ship names a repo's extra images <repo><-suffix>).
// -1 when it is not, or repo is malformed.
func matchLen(ref, repo string) int {
	r := strings.ToLower(strings.TrimSpace(repo))
	if strings.Count(r, "/") != 1 || strings.HasPrefix(r, "/") || strings.HasSuffix(r, "/") {
		return -1
	}
	want := "ghcr.io/" + r
	if ref == want || strings.HasPrefix(ref, want+"-") {
		return len(r)
	}
	return -1
}

// Matches reports whether image (a ref like ghcr.io/Owner/Repo-agent:1.2@sha256:…) is published from one of repos
// ("owner/name"), by name alone. Which project an image belongs to is Owners': another project's longer repo may
// claim it.
func Matches(image string, repos []string) bool {
	ref := imageRepo(image)
	for _, r := range repos {
		if matchLen(ref, r) >= 0 {
			return true
		}
	}
	return false
}

// Owners is the projects an image belongs to, given every project's repos (project id → "owner/name"): those with the
// longest repo it Matches, across all projects. With trick77/ship in one project and trick77/ship-kit in another,
// ghcr.io/trick77/ship-kit belongs to the second only. Two projects registering that same repo both own it. None:
// no project's repo matches.
func Owners(image string, repos map[string][]string) []string {
	ref := imageRepo(image)
	best := -1
	var out []string
	for id, rs := range repos {
		n := -1
		for _, r := range rs {
			n = max(n, matchLen(ref, r))
		}
		switch {
		case n < 0 || n < best:
		case n > best:
			best, out = n, []string{id}
		default:
			out = append(out, id)
		}
	}
	return out
}

// Owns reports whether project projectID is among the image's Owners.
func Owns(image, projectID string, repos map[string][]string) bool {
	return slices.Contains(Owners(image, repos), projectID)
}
