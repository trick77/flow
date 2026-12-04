// Package webpush encrypts a message for a browser push subscription and
// delivers it to the browser vendor's push service: message encryption per
// RFC 8291 (the aes128gcm content coding of RFC 8188), sender identification
// per RFC 8292 (VAPID), and the push request per RFC 8030.
//
// The package holds no state: the VAPID key is derived from the server's
// secret, and subscriptions are stored by the caller.
//
// There is no third-party library behind it on purpose: the two RFCs come
// down to a few dozen lines on top of the standard library, and the Go
// libraries that implement them are small projects below this repository's
// bar for a new dependency.
package webpush
