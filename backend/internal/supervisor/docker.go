package supervisor

import (
	"os"

	"github.com/trick77/flow/internal/layout"
)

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
