package sandboxfake

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/trick77/flow/internal/sandbox"
)

func nic(addr string) sandbox.NIC {
	return sandbox.NIC{Bridge: "flowbr0", Address: netip.PrefixFrom(netip.MustParseAddr(addr), 16),
		Gateway: netip.MustParseAddr("172.30.0.1"), Resolvers: []netip.Addr{netip.MustParseAddr("1.1.1.1")}}
}

// The fake keeps the runtime's state rules: no push into a stopped instance, no delete of a running one.
func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	r := New()
	if err := r.Create(ctx, sandbox.Spec{Name: "p1", Image: "flow-base", NIC: nic("172.30.128.2")}); err != nil {
		t.Fatal(err)
	}
	if err := r.Push(ctx, "p1", sandbox.File{Path: "/x"}); !errors.Is(err, sandbox.ErrState) {
		t.Errorf("push into a stopped instance: %v", err)
	}
	if err := r.Start(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if err := r.Push(ctx, "p1", sandbox.File{Path: "/opt/flow/bin/flowd", Content: []byte("elf"), Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	in, ok := r.Instance("p1")
	if !ok || string(in.Files["/opt/flow/bin/flowd"].Content) != "elf" {
		t.Errorf("instance = %+v", in)
	}
	st, err := r.State(ctx, "p1")
	if err != nil || st.Status != sandbox.StatusRunning || st.IPv4 != "172.30.128.2" {
		t.Errorf("state = %+v, %v", st, err)
	}
	if err := r.Delete(ctx, "p1"); !errors.Is(err, sandbox.ErrState) {
		t.Errorf("delete running: %v", err)
	}
	if err := r.Stop(ctx, "p1", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Instance("p1"); ok {
		t.Error("deleted instance still there")
	}
}

// The bridge's lifecycle as Docker and Incus play it: removing it cuts running instances off and stops new
// starts; making it again lets new starts through but leaves the running ones cut off until restarted.
func TestBridge(t *testing.T) {
	ctx := context.Background()
	r := New()
	_ = r.Create(ctx, sandbox.Spec{Name: "a", Limits: sandbox.Limits{MemoryBytes: 1 << 30}, NIC: nic("172.30.128.1")})
	_ = r.Create(ctx, sandbox.Spec{Name: "b", NIC: nic("172.30.128.2")})
	_ = r.Start(ctx, "a")
	if ports, err := r.BridgePorts(ctx, "flowbr0"); err != nil || len(ports) != 1 || !r.Reachable("a") {
		t.Fatalf("ports %v, %v", ports, err)
	}
	r.RemoveBridge("flowbr0")
	if err := r.Start(ctx, "b"); !errors.Is(err, sandbox.ErrNetworkMissing) {
		t.Errorf("start without bridge: %v", err)
	}
	r.AddBridge("flowbr0")
	if r.Reachable("a") {
		t.Error("a re-attached by itself")
	}
	_ = r.Stop(ctx, "a", time.Second)
	_ = r.Start(ctx, "a")
	if !r.Reachable("a") {
		t.Error("restart did not re-attach")
	}
}
