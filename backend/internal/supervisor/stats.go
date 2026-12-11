package supervisor

import (
	"cmp"
	"context"
	"net/http"
	"os"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// statsMounts are the volumes Stats reports, as the sandbox sees them.
var statsMounts = []string{"/", layout.HomeVolume, layout.WorkVolume}

// Stats implements flowdproto.API: the cgroup's CPU pressure and memory, the volumes' usage (one that cannot be read
// is left out) and, when sizes, the size cache's last measurement.
func (s *Supervisor) Stats(_ context.Context, sizes bool) (flowdproto.Stats, error) {
	p, err := cgroupPressure{root: s.p(layout.CgroupRoot)}.Pressure()
	if err != nil {
		return flowdproto.Stats{}, err
	}
	st := flowdproto.Stats{CPUSomeAvg10: p.CPUSomeAvg10, CPUFullAvg10: p.CPUFullAvg10, MemCurrent: p.MemCurrent,
		MemMax: p.MemMax, Disks: []flowdproto.Disk{}}
	for _, m := range statsMounts {
		if total, used, ok := diskUsage(s.p(m)); ok {
			st.Disks = append(st.Disks, flowdproto.Disk{Mount: m, Total: total, Used: used})
		}
	}
	if sizes {
		st.Sizes, st.SizedAt = s.dirSizes.get()
	}
	return st, nil
}

// statsRoute serves flowdproto.RouteStats: ?sizes=1 asks for the directory sizes.
func (s *Supervisor) statsRoute(w http.ResponseWriter, r *http.Request) {
	var sizes bool
	switch v := r.URL.Query().Get("sizes"); v {
	case "", "0":
	case "1":
		sizes = true
	default:
		reply(w, nil, invalid("sizes %q", v))
		return
	}
	st, err := s.Stats(r.Context(), sizes)
	reply(w, st, err)
}

// sizesFor is how long one measurement of the directory sizes stands: walking the caches, Docker's data and every
// project costs minutes of disk reads on a full volume.
const sizesFor = 10 * time.Minute

// sizeCache holds measure's last result and runs it in the background when that is missing or older than sizesFor;
// get never waits for it, and mu is never held across it.
type sizeCache struct {
	measure func() []flowdproto.DirSize
	now     func() time.Time
	mu      sync.Mutex
	at      time.Time
	list    []flowdproto.DirSize
	sized   bool
	running bool
	// done closes when the measurement under way ends.
	done chan struct{}
}

// get returns the last measurement and when it ended (nil: none yet), and starts a new one when it is due.
func (c *sizeCache) get() ([]flowdproto.DirSize, *time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !c.running && (!c.sized || now.Sub(c.at) >= sizesFor || now.Before(c.at)) {
		c.running = true
		done := make(chan struct{})
		c.done = done
		go c.run(done)
	}
	if !c.sized {
		return nil, nil
	}
	at := c.at
	return slices.Clone(c.list), &at
}

func (c *sizeCache) run(done chan struct{}) {
	defer close(done)
	list := c.measure()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list, c.at, c.sized, c.running = list, c.now(), true, false
}

// wait is the done channel of the measurement under way, or of the last one.
func (c *sizeCache) wait() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.done
}

// agentDockerDataRoot is the rootless daemon's data root (rootful: dockerDataRoot).
const agentDockerDataRoot = layout.Home + "/.local/share/docker"

// dockerData is the data root of the daemon in use, as the sandbox sees it.
func (s *Supervisor) dockerData() string {
	if s.rootlessDocker() {
		return agentDockerDataRoot
	}
	return dockerDataRoot
}

// measureSizes sizes the home volume's build caches, the agent's Docker data, the session logs and each project's
// work directory, largest first; a directory that is not there is left out.
func (s *Supervisor) measureSizes() []flowdproto.DirSize {
	var out []flowdproto.DirSize
	add := func(kind, name, rel string) {
		if fi, err := os.Stat(s.p(rel)); err != nil || !fi.IsDir() {
			return
		}
		out = append(out, flowdproto.DirSize{Kind: kind, Name: name, Bytes: dirSize(s.p(rel))})
	}
	for _, rel := range homeCaches {
		add(flowdproto.SizeCache, path.Base(rel), rel)
	}
	add(flowdproto.SizeDocker, "docker", s.dockerData())
	add(flowdproto.SizeLogs, "sessions", layout.Logs)
	if ents, err := os.ReadDir(s.p(layout.Work)); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				add(flowdproto.SizeProject, e.Name(), path.Join(layout.Work, e.Name()))
			}
		}
	}
	slices.SortFunc(out, func(a, b flowdproto.DirSize) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Name, b.Name))
	})
	return out
}
