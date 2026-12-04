// Package notify sends push notifications to the owner's browsers: it keeps their push subscriptions, knows whether
// a Flow tab is in front (then nothing is pushed: the tab shows it), reads the owner's switch for each kind of
// notification from the profile and hands the message to webpush. Delivery never blocks the caller; a subscription
// the push service calls gone, or one made under another server key, is forgotten.
//
// Nothing here logs a subscription's endpoint path, its keys or a payload.
package notify
