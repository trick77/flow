// What runs on the deploy servers beside what is released, and the owner's
// button that deploys it: on the project's card, in a session, at a
// schedule's run.
export const deploy = {
  label: "{{service}} on {{server}}",
  where: "{{service}} on {{server}}",
  running: "Running {{v}}",
  noVersion: "an unknown version",
  healthy: "Healthy",
  health: "Health: {{health}}",
  notRunning: "Not running",
  // Healthy on the released version although its deploy had given up on it.
  healthyLater: "Healthy now, its last deploy had reported a failure",
  behind: "Released {{v}}, not deployed",
  behindFailed: "Released {{v}}, not deployed. The last deploy failed.",
  notDeployable: "The deploy agent would not deploy it: {{reason}}",
  deploy: "Deploy {{v}}",
  again: "Deploy again",
  deploying: "Deploying {{v}}",
  deployingAny: "Deploying",
  // A deploy found running, just over.
  deployedAny: "Deployed",
  waiting: "Waiting for the service to be healthy",
  failed: "Deploy {{v}} failed",
  failedAny: "The deploy failed",
  noReason: "The deploy agent gave no reason.",
  notStarted: "It could not be started.",
  busy: "A deploy is running already, or the service cannot be deployed now.",
  still: "Now running {{v}}",
  // On a project's card.
  none: "No deploy target",
  unasked: "A deploy server could not be asked",
  loadFailed: "The deploy targets could not be read",
};
