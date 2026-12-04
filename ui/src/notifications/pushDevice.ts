import { deletePushSubscription, putPushSubscription } from "../api";

// This browser's push subscription: asking for permission, subscribing with
// the server's key, telling the server, and undoing it. No React here.

export type PushSupport = "supported" | "needsInstall" | "unsupported";

// PushPermissionError: the owner did not allow notifications. denied is a
// block in the browser's or device's settings; default a dismissed prompt.
export class PushPermissionError extends Error {
  readonly permission: NotificationPermission;

  constructor(permission: NotificationPermission) {
    super(`notification permission ${permission}`);
    this.name = "PushPermissionError";
    this.permission = permission;
  }
}

// appleMobile: an iPhone or iPad; iPadOS asks for desktop pages as a Mac
// with a touch screen.
function appleMobile(): boolean {
  if (/iPhone|iPad|iPod/.test(navigator.userAgent)) return true;
  return navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1;
}

function standalone(): boolean {
  const media =
    typeof window.matchMedia === "function" &&
    window.matchMedia("(display-mode: standalone)").matches;
  return media || (navigator as { standalone?: boolean }).standalone === true;
}

// pushSupport: iOS and iPadOS offer push only to a web app opened from the
// Home Screen; Safari there has no PushManager at all.
export function pushSupport(): PushSupport {
  if (
    "serviceWorker" in navigator &&
    "PushManager" in window &&
    "Notification" in window
  ) {
    return "supported";
  }
  if (appleMobile() && !standalone()) return "needsInstall";
  return "unsupported";
}

// keyBytes decodes a base64url key, the applicationServerKey the browser
// wants as bytes.
export function keyBytes(key: string): Uint8Array<ArrayBuffer> {
  const b64 = key.replace(/-/g, "+").replace(/_/g, "/");
  const raw = atob(b64 + "=".repeat((4 - (b64.length % 4)) % 4));
  const out = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out;
}

// otherKey: the subscription was made with a key other than this one. A
// browser that does not say which key it used is taken at its word.
function otherKey(sub: PushSubscription, key: Uint8Array): boolean {
  const used = sub.options?.applicationServerKey;
  if (!used) return false;
  const bytes = new Uint8Array(used);
  return bytes.length !== key.length || bytes.some((b, i) => b !== key[i]);
}

async function subscribe(
  manager: PushManager,
  publicKey: string,
  existing: PushSubscription | null,
): Promise<PushSubscription> {
  const key = keyBytes(publicKey);
  if (existing) {
    if (!otherKey(existing, key)) return existing;
    await existing.unsubscribe();
  }
  return manager.subscribe({
    userVisibleOnly: true,
    applicationServerKey: key,
  });
}

// store tells the server about the subscription: exactly the three fields
// it takes.
async function store(sub: PushSubscription, publicKey: string): Promise<void> {
  const keys = sub.toJSON().keys ?? {};
  await putPushSubscription({
    endpoint: sub.endpoint,
    keys: { p256dh: keys.p256dh ?? "", auth: keys.auth ?? "" },
    applicationServerKey: publicKey,
  });
}

// registration is the worker registered for the site, if any; it never
// registers one.
async function registration(): Promise<ServiceWorkerRegistration | undefined> {
  if (pushSupport() !== "supported") return undefined;
  return navigator.serviceWorker.getRegistration("/");
}

async function existing(): Promise<PushSubscription | null> {
  const reg = await registration();
  return reg ? reg.pushManager.getSubscription() : null;
}

// enablePush asks for permission, subscribes with the server's key and
// stores the subscription; the endpoint is the answer. The permission prompt
// is the first thing awaited: Safari shows it only inside the tap that asked.
export async function enablePush(publicKey: string): Promise<string> {
  const permission = await Notification.requestPermission();
  if (permission !== "granted") throw new PushPermissionError(permission);
  await navigator.serviceWorker.register("/sw.js");
  const reg = await navigator.serviceWorker.ready;
  const sub = await subscribe(
    reg.pushManager,
    publicKey,
    await reg.pushManager.getSubscription(),
  );
  await store(sub, publicKey);
  return sub.endpoint;
}

// disablePush forgets the subscription on the server (best effort) and in
// the browser.
export async function disablePush(): Promise<void> {
  const sub = await existing();
  if (!sub) return;
  try {
    await deletePushSubscription(sub.endpoint);
  } catch {
    // The browser's side goes anyway; the server drops a dead endpoint on
    // its next push.
  }
  await sub.unsubscribe();
}

// currentEndpoint is this browser's subscription endpoint, or null.
export async function currentEndpoint(): Promise<string | null> {
  const sub = await existing();
  return sub ? sub.endpoint : null;
}

// syncPush runs on app load: a browser that has push on stores its
// subscription again (a renewed one keeps the server's row fresh), made anew
// when the server's key changed. It never prompts and never registers a
// worker; failures are swallowed.
export async function syncPush(publicKey: string): Promise<void> {
  try {
    if (pushSupport() !== "supported") return;
    if (Notification.permission !== "granted") return;
    const reg = await registration();
    if (!reg) return;
    const old = await reg.pushManager.getSubscription();
    if (!old) return;
    await store(await subscribe(reg.pushManager, publicKey, old), publicKey);
  } catch {
    // Next load tries again.
  }
}

// leavePush runs before a sign-out: the subscription goes with it, waited
// for at most ms; never rejects.
export function leavePush(ms = 3000): Promise<void> {
  return new Promise<void>((done) => {
    const timer = setTimeout(done, ms);
    disablePush()
      .catch(() => undefined)
      .then(() => {
        clearTimeout(timer);
        done();
      });
  });
}
