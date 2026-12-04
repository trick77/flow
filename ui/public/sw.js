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
/* global self, URL, MessageChannel, setTimeout, clearTimeout */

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

// How long a window has to say it took the target.
const ACK_MS = 1000;

// navigated posts the target to a window and resolves true once the page
// answers flow:navigated on the port, false after ACK_MS: a window that does
// not listen (the sign-in screen, a page from before this worker) stays
// silent.
function navigated(client, url) {
  return new Promise((resolve) => {
    const channel = new MessageChannel();
    const timer = setTimeout(() => {
      channel.port1.close();
      resolve(false);
    }, ACK_MS);
    channel.port1.onmessage = (e) => {
      if (!e.data || e.data.type !== "flow:navigated") return;
      clearTimeout(timer);
      channel.port1.close();
      resolve(true);
    };
    client.postMessage({ type: "flow:navigate", url }, [channel.port2]);
  });
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const url = samePath(event.notification.data && event.notification.data.url);
  const open = () =>
    self.clients.openWindow(new URL(url, self.location.origin).href);
  event.waitUntil(
    self.clients
      .matchAll({ type: "window", includeUncontrolled: true })
      .then((clients) => {
        const client = pickClient(clients);
        if (!client) return open();
        // The page routes itself; client.navigate() would reload it and drop
        // drafts and open streams. A window that cannot be focused or does
        // not take the target gives way to a new one.
        return client
          .focus()
          .then(
            () => navigated(client, url),
            () => false,
          )
          .then((ok) => (ok ? undefined : open()));
      }),
  );
});
