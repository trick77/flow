import { deletePushSubscription, putPushSubscription } from "../api";
import { readStored } from "../shell/storage";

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

// madeWith says whether the subscription was made with this key: "unknown"
// when the browser does not say which key it used. The server is never told
// a key that is not known.
function madeWith(
  sub: PushSubscription,
  key: Uint8Array,
): "same" | "other" | "unknown" {
  const used = sub.options?.applicationServerKey;
  if (!used) return "unknown";
  const bytes = new Uint8Array(used);
  const same =
    bytes.length === key.length && bytes.every((b, i) => b === key[i]);
  return same ? "same" : "other";
}

function subscribe(
  manager: PushManager,
  publicKey: string,
): Promise<PushSubscription> {
  return manager.subscribe({
    userVisibleOnly: true,
    applicationServerKey: keyBytes(publicKey),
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
// A subscription made with another or an unknown key is made anew. When the
// server refuses the one this call made, it goes again: the browser must
// not say "on" with nothing stored on the server. One that existed before
// stays.
export async function enablePush(publicKey: string): Promise<string> {
  const permission = await Notification.requestPermission();
  if (permission !== "granted") throw new PushPermissionError(permission);
  await navigator.serviceWorker.register("/sw.js");
  const reg = await navigator.serviceWorker.ready;
  const old = await reg.pushManager.getSubscription();
  if (old && madeWith(old, keyBytes(publicKey)) === "same") {
    await store(old, publicKey);
    return old.endpoint;
  }
  if (old) await old.unsubscribe();
  const sub = await subscribe(reg.pushManager, publicKey);
  try {
    await store(sub, publicKey);
  } catch (err) {
    await sub.unsubscribe().catch(() => undefined);
    throw err;
  }
  return sub.endpoint;
}

// RENEWING marks a subscription given up for the server's new key whose
// replacement is not made yet: without it a failed subscribe would leave a
// browser that looks as if push had been turned off.
const RENEWING = "flow.push.renewing";

function setRenewing(on: boolean): void {
  try {
    if (on) window.localStorage.setItem(RENEWING, "1");
    else window.localStorage.removeItem(RENEWING);
  } catch {
    // Without storage a failed renewal stays off until Turn on.
  }
}

// disablePush forgets the subscription on the server (best effort) and in
// the browser.
export async function disablePush(): Promise<void> {
  setRenewing(false);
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
// when the server's key changed. One whose key the browser does not say is
// left alone: storing it would claim a key that is not known (Turn on makes
// it anew). It never prompts and never registers a worker; failures are
// swallowed, and a renewal cut short is made up for on the next load.
export async function syncPush(publicKey: string): Promise<void> {
  try {
    if (pushSupport() !== "supported") return;
    if (Notification.permission !== "granted") return;
    const reg = await registration();
    if (!reg) return;
    const old = await reg.pushManager.getSubscription();
    if (!old && readStored(RENEWING) === null) return;
    const made = old ? madeWith(old, keyBytes(publicKey)) : "other";
    if (made === "unknown") return;
    let sub = old;
    if (!sub || made === "other") {
      setRenewing(true);
      await old?.unsubscribe();
      sub = await subscribe(reg.pushManager, publicKey);
    }
    setRenewing(false);
    await store(sub, publicKey);
  } catch {
    // Next load tries again.
  }
}

// dropPush unsubscribes this browser without telling the server, after a
// sign-out went through (the server would refuse the call then): the push
// service reports the endpoint gone and the server forgets it at its next
// send. Never rejects.
export async function dropPush(): Promise<void> {
  setRenewing(false);
  try {
    const sub = await existing();
    if (sub) await sub.unsubscribe();
  } catch {
    // Best effort.
  }
}
