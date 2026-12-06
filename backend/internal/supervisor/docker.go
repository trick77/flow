package supervisor

import (
	"context"
	"os"
	"strings"

	"github.com/trick77/flow/internal/layout"
)

// rootlessDockerUnit is the agent's rootless daemon's user unit.
const rootlessDockerUnit = "docker.service"

// rootlessDockerDown asks the agent's user manager, as root, for the rootless daemon's unit: down is true only when
// it is inactive or failed with no job queued, so nothing is starting it. Any other state, or the query failing (the
// user manager not up yet), is not down. state is the unit's ActiveState, "" when unknown.
func (s *Supervisor) rootlessDockerDown(ctx context.Context) (state string, down bool) {
	if s.o.Run == nil {
		return "", false
	}
	out, err := s.o.Run.Run(ctx, Cmd{Name: "systemctl", Args: []string{"--machine=" + layout.AgentUser + "@.host",
		"--user", "show", rootlessDockerUnit, "-p", "ActiveState", "-p", "Job"}, Limit: 4096})
	if err != nil {
		return "", false
	}
	var job string
	haveState := false
	for line := range strings.Lines(string(out)) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "ActiveState":
			state, haveState = v, true
		case "Job":
			job = v
		}
	}
	if !haveState {
		return "", false
	}
	return state, (state == "inactive" || state == "failed") && job == ""
}

// rootlessDocker reports whether the sandbox's Docker is the agent's rootless daemon: the image carries its user
// unit. Decided by the unit file, not the socket: right after a boot the socket is not there yet, and a missing
// socket must read as Docker unreachable, never as the rootful daemon.
func (s *Supervisor) rootlessDocker() bool {
	_, err := os.Stat(s.p(layout.DockerUserUnit))
	return err == nil
}

// activeDockerSock is the Engine API socket of the daemon in use (below Root).
func (s *Supervisor) activeDockerSock() string {
	if s.rootlessDocker() {
		return s.rootlessSock
	}
	return s.dockerSock
}

// dockerVolumes is where the local driver of the daemon in use keeps its volumes, as the sandbox sees it.
func (s *Supervisor) dockerVolumes() string {
	if s.rootlessDocker() {
		return layout.AgentVolumeRoot
	}
	return dockerVolumeRoot
}

// agentDockerEnv is what a process of the agent needs to reach the rootless daemon; nil for the rootful one, which
// the default socket serves.
func (s *Supervisor) agentDockerEnv() []string {
	if !s.rootlessDocker() {
		return nil
	}
	return []string{"XDG_RUNTIME_DIR=" + layout.AgentRuntimeDir, "DOCKER_HOST=unix://" + layout.AgentDockerSock}
}
