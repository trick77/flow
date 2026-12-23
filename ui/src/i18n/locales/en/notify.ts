// The app-wide notice stack (bottom right). Owned by the notify area.
export const notify = {
  // A notice's take-back button and its close button.
  undo: "Undo",
  dismiss: "Dismiss",
  // The title line of a failed action's notice; its body says why.
  actionFailed: "That did not work",
  // sandbox_setup_failed in the sandbox's notice and in Settings, whose own
  // texts are not loaded when the notice shows.
  sandboxSetupFailed:
    "A setup script failed. Its setup log says why; fix the script, then retry setup on the project's card.",
};
