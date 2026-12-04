// Package preview is the reverse proxy for preview hosts (flow-<session short id>-<port>.<preview domain>) to
// flowdproto.API.Port, its one-use sign-in tickets and preview-host cookie, and httpapi.Previews. It strips its own
// cookie and the Authorization header before forwarding (the app's cookies pass) and every domain-wide Set-Cookie
// from the answer. Owner: preview area (docs/ownership.md).
package preview
