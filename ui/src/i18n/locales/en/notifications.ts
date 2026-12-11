// Push notifications: the Settings section, this device's subscription.
// Owned by the notifications area.
export const notifications = {
  title: "Notifications",
  hint: "Push notifications from Flow on the devices you turn them on for.",
  // This device.
  device: "This device",
  deviceOn: "On for this device.",
  deviceOff: "Off for this device.",
  turnOn: "Turn on",
  turnOff: "Turn off",
  sendTest: "Send test",
  serverOff: "Notifications are off on this server.",
  needsInstall:
    "On iPhone and iPad, notifications work only for apps on the Home Screen: in Safari tap Share, then Add to Home Screen, open Flow from there and turn them on here.",
  unsupported: "This browser can't receive notifications.",
  denied:
    "Notifications for Flow are blocked in this browser's or device's settings. Allow them there and reload.",
  dismissed:
    "Notifications weren't allowed. Press the button again and choose Allow.",
  testSent: "Sent. It should appear in a moment.",
  testGone: "This device is no longer subscribed. Turn notifications on again.",
  testRefused: "The push service refused the message.",
  // What is sent.
  kinds: "Notify me when",
  kindsAll: "All {{total}} events",
  kindsSome: "{{n}} of {{total}} events",
  kindsHint: "These apply to every device.",
  needsYou: "A session needs me",
  needsYouHint: "An approval, a question or a plan waits.",
  turnDone: "A turn finished",
  turnFailed: "A turn failed",
  system: "Something outside a session broke",
  systemHint:
    "The sandbox or a repo's setup failed, or the GitHub connection was lost.",
  note: "Nothing is sent while Flow is in front and you are using it. A notification shows what happened, the session's title and project, and the start of what the agent wrote.",
};
