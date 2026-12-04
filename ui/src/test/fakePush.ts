// fakePush stands in for the browser's push APIs jsdom lacks: Notification,
// PushManager and navigator.serviceWorker with one registration. log records
// what the code under test did, in order.

export interface FakePushOptions {
  // permission is Notification.permission; answer what requestPermission
  // resolves to (granted by default).
  permission?: NotificationPermission;
  answer?: NotificationPermission;
  // registered: a worker is registered already (getRegistration finds it).
  registered?: boolean;
  // subscribed: the browser holds a subscription made with this key
  // (base64url), or null when it does not say which.
  subscribed?: string | null;
  // hang makes getSubscription never settle.
  hang?: boolean;
}

export interface FakeSubscription {
  endpoint: string;
  options: { applicationServerKey: ArrayBuffer | null };
  unsubscribe: () => Promise<boolean>;
  toJSON: () => PushSubscriptionJSON;
}

export interface FakePush {
  log: string[];
  permission: NotificationPermission;
  subscription: FakeSubscription | null;
  registered: boolean;
  // subscribeKeys: the applicationServerKey of each subscribe call.
  subscribeKeys: Uint8Array[];
  uninstall: () => void;
}

export function keyOf(b64url: string): ArrayBuffer {
  const b64 = b64url.replace(/-/g, "+").replace(/_/g, "/");
  const raw = atob(b64 + "=".repeat((4 - (b64.length % 4)) % 4));
  const out = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out.buffer;
}

export function installPush(opts: FakePushOptions = {}): FakePush {
  let n = 0;
  const push: FakePush = {
    log: [],
    permission: opts.permission ?? "default",
    subscription: null,
    registered: opts.registered ?? opts.subscribed !== undefined,
    subscribeKeys: [],
    uninstall: () => {},
  };
  const makeSub = (key: ArrayBuffer | null): FakeSubscription => {
    n++;
    const endpoint = `https://push.example/ep-${n}`;
    const sub: FakeSubscription = {
      endpoint,
      options: { applicationServerKey: key },
      unsubscribe: async () => {
        push.log.push(`unsubscribe ${endpoint}`);
        if (push.subscription === sub) push.subscription = null;
        return true;
      },
      toJSON: () => ({
        endpoint,
        expirationTime: null,
        keys: { p256dh: `p256dh-${n}`, auth: `auth-${n}` },
      }),
    };
    return sub;
  };
  if (opts.subscribed !== undefined) {
    push.subscription = makeSub(
      opts.subscribed === null ? null : keyOf(opts.subscribed),
    );
  }
  const pushManager = {
    getSubscription: () =>
      opts.hang
        ? new Promise<never>(() => {})
        : Promise.resolve(push.subscription),
    subscribe: async (o: {
      userVisibleOnly: boolean;
      applicationServerKey: Uint8Array;
    }) => {
      push.log.push("subscribe");
      push.subscribeKeys.push(o.applicationServerKey);
      push.subscription = makeSub(
        new Uint8Array(o.applicationServerKey).buffer,
      );
      return push.subscription;
    },
  };
  const registration = { pushManager };
  const serviceWorker = Object.assign(new EventTarget(), {
    register: async (url: string) => {
      push.log.push(`register ${url}`);
      push.registered = true;
      return registration;
    },
    getRegistration: async () => (push.registered ? registration : undefined),
    ready: Promise.resolve(registration),
  });
  class FakeNotification {
    static get permission() {
      return push.permission;
    }
    static async requestPermission() {
      push.log.push("requestPermission");
      push.permission = opts.answer ?? "granted";
      return push.permission;
    }
  }
  vi.stubGlobal("Notification", FakeNotification);
  vi.stubGlobal("PushManager", class {});
  Object.defineProperty(navigator, "serviceWorker", {
    configurable: true,
    value: serviceWorker,
  });
  push.uninstall = () => {
    delete (navigator as { serviceWorker?: unknown }).serviceWorker;
  };
  return push;
}

// workerMessage dispatches a message from the service worker to the page;
// with a port it carries one to answer on, as the worker's click does.
// Returns what the page answered on it.
export function workerMessage(data: unknown, withPort = false): unknown[] {
  const worker = navigator.serviceWorker as unknown as EventTarget;
  const answers: unknown[] = [];
  const event = new Event("message");
  const port = { postMessage: (m: unknown) => answers.push(m) };
  Object.defineProperties(event, {
    data: { value: data },
    ports: { value: withPort ? [port] : [] },
  });
  worker.dispatchEvent(event);
  return answers;
}
