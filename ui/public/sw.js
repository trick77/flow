/*
 * Flow's service worker. It exists only to receive push messages and to bring
 * the right page forward when a notification is clicked. It caches nothing
 * and has no fetch handler on purpose: every request goes to the network as
 * if no worker were installed, so a deploy never serves a stale UI and the
 * worker cannot break page loads.
 *
 * Plain script, no build step: Vite copies it from public/ to the site root,
 * which gives it scope "/".
 */
/* global self, URL */

self.addEventListener("install", () => {
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim());
});

// A path inside Flow, or "/" for anything else. The payload comes from our
// own server, but the worker must never open or announce a foreign origin:
// "//host" and "/\host" are protocol-relative in browsers.
function samePath(url) {
  if (
    typeof url === "string" &&
    url.startsWith("/") &&
    !url.startsWith("//") &&
    !url.includes("\\")
  ) {
    return url;
  }
  return "/";
}

function readPayload(event) {
  if (!event.data) return {};
  try {
    return event.data.json() || {};
  } catch {
    return { body: event.data.text() };
  }
}

self.addEventListener("push", (event) => {
  const data = readPayload(event);
  // Always show a notification: Safari revokes a subscription that receives
  // a push without showing one.
  event.waitUntil(
    self.registration.showNotification(data.title || "Flow", {
      body: data.body || "",
      icon: "/icon-192.png",
      badge: "/icon-192.png",
      tag: data.tag || undefined,
      renotify: Boolean(data.tag),
      data: { url: samePath(data.url) },
    }),
  );
});

function pickClient(clients) {
  const own = clients.filter(
    (c) => new URL(c.url).origin === self.location.origin,
  );
  return (
    own.find((c) => c.focused) ||
    own.find((c) => c.visibilityState === "visible") ||
    own[0]
  );
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const url = samePath(event.notification.data && event.notification.data.url);
  event.waitUntil(
    self.clients
      .matchAll({ type: "window", includeUncontrolled: true })
      .then((clients) => {
        const client = pickClient(clients);
        if (!client) {
          return self.clients.openWindow(
            new URL(url, self.location.origin).href,
          );
        }
        // The page routes itself; client.navigate() would reload it and drop
        // drafts and open streams.
        return client.focus().then(() => {
          client.postMessage({ type: "flow:navigate", url });
        });
      }),
  );
});
