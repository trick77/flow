package supervisor

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/trick77/flow/internal/layout"
)

// TestSwitchToAgentAsRoot runs the real switch to the agent user: TestMain makes the package's other tests act
// unprivileged, this one turns that off for its run. Not parallel: it flips the switch the others read.
func TestSwitchToAgentAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	unprivileged.Store(false)
	t.Cleanup(func() { unprivileged.Store(true) })

	// A root without the agent's ids mapped (user namespace), without CAP_SETUID/SETGID, or an image without id
	// cannot run what follows: no failure of this package. Probed with and without the groups asAgent sets.
	for _, cred := range []*syscall.Credential{agentCredential(nil), agentCredential(agentGroups())} {
		probe := exec.Command("id", "-u")
		probe.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
		if err := probe.Run(); err != nil {
			t.Skipf("this root cannot run id as the agent user (groups %v): %v", cred.Groups, err)
		}
	}

	uid, gid := strconv.Itoa(layout.AgentUID), strconv.Itoa(layout.AgentGID)
	ctx := context.Background()
	for _, tc := range []struct {
		flag    string
		asAgent bool
		want    string
	}{
		{"-u", true, uid},
		{"-g", true, gid},
		{"-u", false, strconv.Itoa(os.Geteuid())},
		{"-g", false, strconv.Itoa(os.Getegid())},
	} {
		out, err := ExecRunner{}.Run(ctx, Cmd{Name: "id", Args: []string{tc.flag}, AsAgent: tc.asAgent})
		if err != nil {
			t.Fatalf("Run id %s (AsAgent %v): %v", tc.flag, tc.asAgent, err)
		}
		if got := strings.TrimSpace(string(out)); got != tc.want {
			t.Errorf("Run id %s (AsAgent %v) = %q, want %q", tc.flag, tc.asAgent, got, tc.want)
		}
	}

	for flag, want := range map[string]string{"-u": uid, "-g": gid} {
		cmd := exec.Command("id", flag)
		asAgent(cmd)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("asAgent id %s: %v", flag, err)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("asAgent id %s = %q, want %q", flag, got, want)
		}
	}
}
