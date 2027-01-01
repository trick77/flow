package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const deployDir = "../../../deploy"

// firewallStub stands in for firewall-cmd: a policy is a directory under $FW, its settings are files in it. A use
// it does not know fails the run.
const firewallStub = `#!/bin/sh
p="" op="" arg=""
for a in "$@"; do
	case "$a" in
	-q | --permanent) ;;
	--policy=*) p="${a#*=}" ;;
	--*=*) op="${a%%=*}" arg="${a#*=}" ;;
	*) op="$a" ;;
	esac
done
d="$FW/$p"
case "$op" in
--get-policies) ls "$FW" | tr '\n' ' '; echo; exit 0 ;;
--new-policy) mkdir "$FW/$arg" && : >"$FW/$arg/rules"; exit ;;
--delete-policy) rm -r "${FW:?}/${arg:?}"; exit ;;
esac
[ -n "$p" ] && [ -d "$d" ] || { echo "Error: INVALID_POLICY: $p" >&2; exit 112; }
case "$op" in
--list-rich-rules) cat "$d/rules" ;;
--query-rich-rule) grep -qxF "$arg" "$d/rules" ;;
--add-rich-rule) printf '%s\n' "$arg" >>"$d/rules" ;;
--remove-rich-rule) grep -vxF "$arg" "$d/rules" >"$d/new"; mv "$d/new" "$d/rules" ;;
--get-priority) cat "$d/priority" 2>/dev/null || echo -1 ;;
--set-priority) echo "$arg" >"$d/priority" ;;
--query-ingress-zone) grep -qx "$arg" "$d/ingress" 2>/dev/null ;;
--add-ingress-zone) echo "$arg" >>"$d/ingress" ;;
--query-egress-zone) grep -qx "$arg" "$d/egress" 2>/dev/null ;;
--add-egress-zone) echo "$arg" >>"$d/egress" ;;
*) echo "stub: unexpected: $*" >&2; exit 99 ;;
esac
`

// lockDriver is one setup run as host-setup.sh orders it, with the lock's policy only; LOCK_BLOCK is cut out of
// host-setup.sh (lockBlock).
const lockDriver = `set -eu
SCRIPT=host-setup
. "$HOST_LIB"
check_settings
manifest_settings
egress_address
POLICIES=""
. "$LOCK_BLOCK"
`

// lockBlock is host-setup.sh's policy function and everything from there up to the firewalld reload.
func lockBlock(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(deployDir, "host-setup.sh"))
	if err != nil {
		t.Fatal(err)
	}
	exists := regexp.MustCompile(`(?m)^policy_exists\(\) .*\n`).Find(b)
	block := regexp.MustCompile(`(?ms)^reload=0\n.*?^if \[ "\$reload" = 1 \]`).Find(b)
	if exists == nil || block == nil {
		t.Fatal("host-setup.sh: lock block not found")
	}
	text := string(block)
	return string(exists) + text[:strings.LastIndex(text, "\n")+1]
}

// lockState is what a run leaves: the manifest's lock line, its addresses and those in the policy's rules.
type lockState struct {
	locked          bool
	recorded, rules string
}

const lockAddressLine = "egress-lock-address "

func readLockState(t *testing.T, manifest, rules string) lockState {
	t.Helper()
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(b)
	}
	var s lockState
	var recorded, held []string
	for line := range strings.Lines(read(manifest)) {
		line = strings.TrimSpace(line)
		s.locked = s.locked || line == "egress-lock"
		if a, ok := strings.CutPrefix(line, lockAddressLine); ok {
			recorded = append(recorded, a)
		}
	}
	for _, m := range regexp.MustCompile(`source address="([^"]*)"`).FindAllStringSubmatch(read(rules), -1) {
		held = append(held, m[1])
	}
	s.recorded, s.rules = strings.Join(recorded, " "), strings.Join(held, " ")
	return s
}

// TestHostSetup_egressLockAddress runs the scripts' own functions: a rerun without BACKEND_SANDBOX_ADDRESS must keep
// the address the lock was made for, not move it to the default and leave the sandbox unlocked.
func TestHostSetup_egressLockAddress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell scripts")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	hostLib, err := filepath.Abs(filepath.Join(deployDir, "host-lib.sh"))
	if err != nil {
		t.Fatal(err)
	}

	// The only PATH a run gets: no real firewall-cmd, incus, nft or systemctl.
	tools := t.TempDir()
	for _, name := range strings.Fields("awk sed grep sort tail head cat tr wc mkdir mv rm ls date dirname chmod") {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(tools, "firewall-cmd"), firewallStub, 0o700)
	scripts := t.TempDir()
	driver, block := filepath.Join(scripts, "driver.sh"), filepath.Join(scripts, "lock-block.sh")
	write(driver, lockDriver, 0o600)
	write(block, lockBlock(t), 0o600)

	const (
		first = "172.30.128.1" // the default: the range's lowest
		own   = "172.30.130.7"
		other = "172.30.131.9"
	)
	lock := []string{"policy flow-sb-egress", "egress-lock"}
	recorded := append(slices.Clone(lock), lockAddressLine+own)
	for _, c := range []struct {
		name     string
		manifest []string
		rules    []string // addresses in the policy's rules; nil: no policy
		env      string
		refused  bool // the run dies and changes nothing
		want     lockState
		says     string
	}{
		{name: "first lock takes the default", env: "EGRESS_LOCK=1", want: lockState{true, first, first}},
		{name: "rerun keeps the recorded address", manifest: recorded, rules: []string{own},
			want: lockState{true, own, own}},
		{name: "the variable moves the lock", manifest: recorded, rules: []string{own},
			env: "BACKEND_SANDBOX_ADDRESS=" + other, want: lockState{true, other, other},
			says: "WARNING: the egress lock moves from " + own + " to " + other},
		{name: "a lock without a record keeps its rule's address", manifest: lock, rules: []string{own},
			want: lockState{true, own, own}},
		{name: "several addresses in the rules", manifest: lock, rules: []string{own, other}, refused: true,
			want: lockState{true, "", own + " " + other}, says: "names several addresses"},
		{name: "no address to be found", manifest: lock, refused: true, want: lockState{true, "", ""},
			says: "without the address it holds"},
		{name: "the address lies outside the range", manifest: recorded, rules: []string{own},
			env: "BACKEND_SANDBOX_RANGE=172.30.192.0/18", refused: true, want: lockState{true, own, own},
			says: "not an address of the sandbox range"},
		{name: "unlocking forgets the address", manifest: recorded, rules: []string{own}, env: "EGRESS_LOCK=0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			work := t.TempDir()
			manifest := filepath.Join(work, "state", "manifest")
			fw := filepath.Join(work, "fw")
			policy := filepath.Join(fw, "flow-sb-egress")
			if err := os.MkdirAll(fw, 0o750); err != nil {
				t.Fatal(err)
			}
			if c.manifest != nil {
				write(manifest, strings.Join(c.manifest, "\n")+"\n", 0o600)
			}
			if c.rules != nil {
				var rules strings.Builder
				for _, a := range c.rules {
					rules.WriteString(`rule family="ipv4" source address="` + a +
						`" destination NOT address="172.30.0.0/16" reject` + "\n")
				}
				write(filepath.Join(policy, "rules"), rules.String(), 0o600)
				write(filepath.Join(policy, "priority"), "-10\n", 0o600)
				write(filepath.Join(policy, "ingress"), "docker\n", 0o600)
				write(filepath.Join(policy, "egress"), "ANY\n", 0o600)
			}

			cmd := exec.CommandContext(t.Context(), sh, driver)
			cmd.Env = []string{"PATH=" + tools, "FW=" + fw, "STATE_DIR=" + filepath.Dir(manifest),
				"HOST_LIB=" + hostLib, "LOCK_BLOCK=" + block}
			if c.env != "" {
				cmd.Env = append(cmd.Env, c.env)
			}
			out, err := cmd.CombinedOutput()
			wantExit := 0
			if c.refused {
				wantExit = 1
			}
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			if got := cmd.ProcessState.ExitCode(); got != wantExit {
				t.Errorf("exit %d, want %d", got, wantExit)
			}
			if got := readLockState(t, manifest, filepath.Join(policy, "rules")); got != c.want {
				t.Errorf("left %+v, want %+v", got, c.want)
			}
			if !strings.Contains(string(out), c.says) {
				t.Errorf("does not say %q", c.says)
			}
			// A tool the private PATH lacks or a call the stub does not know may fail unseen inside a pipe.
			if strings.Contains(string(out), "not found") || strings.Contains(string(out), "stub: unexpected") {
				t.Error("the run reached for something the test does not provide")
			}
			if t.Failed() {
				t.Logf("output:\n%s", out)
			}
		})
	}
}
