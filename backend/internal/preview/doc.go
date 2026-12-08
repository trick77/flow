// Package preview is the reverse proxy for preview hosts (preview-<session short id>-<port>.<preview domain>) to
// flowdproto.API.Port, its one-use sign-in tickets and preview-host cookie, and httpapi.Previews. The browser's
// cookies reach the app as sent, but for Flow's preview cookie and the drop list (the parent domain's sign-in
// cookies, sent to a preview domain under Flow's); Authorization never does, and every domain-wide Set-Cookie is
// dropped from the answer. Owner: preview area (docs/ownership.md).
package preview
