package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// dockerObjects is a Docker Engine on a unix socket for the janitor: it lists its containers (all=1 required),
// volumes and networks, inspects containers and networks, and removes all three. It records every container removal's
// query, each container removed ("<id> v=<v>"), each volume removed, and each network asked for by id.
type dockerObjects struct {
	sock            string
	mu              sync.Mutex
	containers      []map[string]any
	inspect         map[string]map[string]any
	containerStatus map[string]int
	volumes         []map[string]any
	volumeStatus    map[string]int
	networks        []map[string]any
	netContainers   map[string]map[string]any
	deleteQueries   []string
	gone            []string
	goneVolumes     []string
	goneNetworks    []string
	netAsked        []string
}

func newDockerObjects(t *testing.T) *dockerObjects {
	t.Helper()
	dir, err := os.MkdirTemp("", "dk") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	d := &dockerObjects{sock: filepath.Join(dir, "docker.sock"), inspect: map[string]map[string]any{},
		containerStatus: map[string]int{}, volumeStatus: map[string]int{}, netContainers: map[string]map[string]any{}}
	ln, err := net.Listen("unix", d.sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(d.serve)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return d
}

func (d *dockerObjects) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/containers/json":
		if r.URL.Query().Get("all") != "1" {
			http.Error(w, "all=1 expected", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(d.containers)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json"):
		ci, ok := d.inspect[strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(ci)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
		id := strings.TrimPrefix(p, "/containers/")
		d.deleteQueries = append(d.deleteQueries, id+" "+r.URL.RawQuery)
		if st := d.containerStatus[id]; st != 0 {
			http.Error(w, "refused", st)
			return
		}
		d.gone = append(d.gone, id+" v="+r.URL.Query().Get("v"))
		d.containers = slices.DeleteFunc(d.containers, func(c map[string]any) bool { return c["Id"] == id })
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && p == "/volumes":
		_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": d.volumes, "Warnings": nil})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/volumes/"):
		name := strings.TrimPrefix(p, "/volumes/")
		if st := d.volumeStatus[name]; st != 0 {
			http.Error(w, "refused", st)
			return
		}
		d.goneVolumes = append(d.goneVolumes, name)
		d.volumes = slices.DeleteFunc(d.volumes, func(v map[string]any) bool { return v["Name"] == name })
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && p == "/networks":
		_ = json.NewEncoder(w).Encode(d.networks)
	case strings.HasPrefix(p, "/networks/"):
		id := strings.TrimPrefix(p, "/networks/")
		d.netAsked = append(d.netAsked, id)
		i := slices.IndexFunc(d.networks, func(n map[string]any) bool { return n["Id"] == id })
		if i < 0 {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			n := map[string]any{"Id": id, "Name": d.networks[i]["Name"], "Created": d.networks[i]["Created"],
				"Containers": d.netContainers[id]}
			_ = json.NewEncoder(w).Encode(n)
			return
		}
		d.goneNetworks = append(d.goneNetworks, id)
		d.networks = slices.Delete(d.networks, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// add adds a container in state with labels and mounts, ended at ended (the zero time: never started) and created
// at created.
func (d *dockerObjects) add(id, state string, labels map[string]string, mounts []map[string]string, created,
	ended time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers = append(d.containers, map[string]any{"Id": id, "State": state, "Labels": labels, "Mounts": mounts})
	finished := "0001-01-01T00:00:00Z"
	if !ended.IsZero() {
		finished = ended.UTC().Format(time.RFC3339Nano)
	}
	d.inspect[id] = map[string]any{"Created": created.UTC().Format(time.RFC3339Nano),
		"State": map[string]any{"FinishedAt": finished}}
}

// attach puts the container id on the network name (network id netID) in the listing.
func (d *dockerObjects) attach(id, name, netID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.containers {
		if c["Id"] == id {
			c["NetworkSettings"] = map[string]any{"Networks": map[string]any{name: map[string]string{"NetworkID": netID}}}
		}
	}
}

func (d *dockerObjects) addVolume(name string, anonymous bool, mountpoint string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	labels := map[string]string{}
	if anonymous {
		labels[anonymousVolume] = ""
	}
	d.volumes = append(d.volumes, map[string]any{"Name": name, "Labels": labels, "Mountpoint": mountpoint})
}

func (d *dockerObjects) addNetwork(id, name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.networks = append(d.networks, map[string]any{"Id": id, "Name": name, "Containers": map[string]any{}})
}

// drop removes the container id from the listing.
func (d *dockerObjects) drop(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers = slices.DeleteFunc(d.containers, func(c map[string]any) bool { return c["Id"] == id })
}

// requests are the container removal queries, the networks removed and the networks asked for.
func (d *dockerObjects) requests() (queries, networksGone, networksAsked []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.deleteQueries), slices.Clone(d.goneNetworks), slices.Clone(d.netAsked)
}

func (d *dockerObjects) removed() (containers, volumes []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	containers, volumes = slices.Clone(d.gone), slices.Clone(d.goneVolumes)
	slices.Sort(containers)
	slices.Sort(volumes)
	return containers, volumes
}

// dockerJanitor is a supervisor below a fresh root whose Docker is d, with the janitor's clock at *now; its log
// (debug and up) goes to the buffer.
func dockerJanitor(t *testing.T, d *dockerObjects, now *time.Time) (*Supervisor, string, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	logs := &bytes.Buffer{}
	s := New(Options{Root: root, Units: janitorUnits{}, Run: &janitorRunner{},
		Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if d != nil {
		s.dockerSock = d.sock
	}
	old := janitorNow
	janitorNow = func() time.Time { return *now }
	t.Cleanup(func() { janitorNow = old })
	return s, root, logs
}

// dockerPass runs the janitor's Docker call: its summary.
func dockerPass(t *testing.T, s *Supervisor) string {
	t.Helper()
	r, err := s.Janitor(context.Background(), flowdproto.JanitorOptions{SkipReleases: true, SkipDisk: true})
	if err != nil {
		t.Fatal(err)
	}
	return r.Docker
}

// stateFile reads the janitor's Docker state; the zero state when there is none.
func stateFile(t *testing.T, root string) dockerState {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, layout.JanitorDocker))
	if os.IsNotExist(err) {
		return dockerState{}
	}
	if err != nil {
		t.Fatal(err)
	}
	var st dockerState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatalf("state %q: %v", b, err)
	}
	return st
}

// volumeState is the state's volume entries as name → unreferencedSince.
func volumeState(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	for name, e := range stateFile(t, root).Volumes {
		m[name] = e.UnreferencedSince
	}
	return m
}

// writeVolumeState writes a state whose volumes are name → unreferencedSince.
func writeVolumeState(t *testing.T, root string, since map[string]string) {
	t.Helper()
	st := dockerState{Volumes: map[string]volumeEntry{}}
	for name, at := range since {
		st.Volumes[name] = volumeEntry{UnreferencedSince: at}
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	writeStateFile(t, root, string(b))
}

func writeStateFile(t *testing.T, root, content string) {
	t.Helper()
	p := filepath.Join(root, layout.JanitorDocker)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// volumeDir makes a local volume's mountpoint below root with one file, everything last read and changed at at; the
// mountpoint as Docker reports it.
func volumeDir(t *testing.T, root, name string, at time.Time) string {
	t.Helper()
	return volumeDirBelow(t, root, dockerVolumeRoot, name, at)
}

// volumeDirBelow is volumeDir for the daemon whose volumes lie below volumes.
func volumeDirBelow(t *testing.T, root, volumes, name string, at time.Time) string {
	t.Helper()
	mp := volumes + "/" + name + "/_data"
	dir := filepath.Join(root, mp)
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "sub", "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, filepath.Join(dir, "sub"), dir} {
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return mp
}

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

// A stopped container whose Compose directory is gone goes at once, its anonymous volumes with it, never forced; a
// running one with the same label stays.
func TestJanitorDocker_removesOrphans(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, _, _ := dockerJanitor(t, d, &now)
	gone := map[string]string{composeWorkingDir: layout.Worktree(testPD, "old", "toolkit")}
	d.add("orphan", "exited", gone, nil, now.Add(-2*time.Hour), now.Add(-time.Hour))
	d.add("up", "running", gone, nil, now.Add(-2*time.Hour), time.Time{})
	sum := dockerPass(t, s)
	if cs, _ := d.removed(); !slices.Equal(cs, []string{"orphan v=1"}) {
		t.Errorf("removed %v, want [orphan v=1]", cs)
	}
	if q, _, _ := d.requests(); !slices.Equal(q, []string{"orphan v=1"}) {
		t.Errorf("removal queries %q, want [orphan v=1]", q)
	}
	if !strings.HasPrefix(sum, "containers removed: 1; image prune: ") {
		t.Errorf("summary %q", sum)
	}
}

// A container listed as stopped that started since (Docker answers 409 without force) is skipped: not counted, not
// logged as a failure, never forced.
func TestJanitorDocker_startedSinceListingIsSkipped(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, _, logs := dockerJanitor(t, d, &now)
	d.add("started", "exited", map[string]string{composeWorkingDir: "/gone/app"}, nil, now.Add(-day),
		now.Add(-time.Hour))
	d.containerStatus["started"] = http.StatusConflict
	sum := dockerPass(t, s)
	if strings.Contains(sum, "containers removed") {
		t.Errorf("summary %q", sum)
	}
	if q, _, _ := d.requests(); !slices.Equal(q, []string{"started v=1"}) {
		t.Errorf("removal queries %q, want [started v=1]", q)
	}
	if strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("logged as a failure:\n%s", logs)
	}
}

// A stopped container ended more than two weeks ago goes, one ended less stays, one whose bind mount lies in an
// existing session directory stays; one never started counts from its creation.
func TestJanitorDocker_removesStaleContainers(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	wt := layout.Worktree(testPD, "demo", "toolkit")
	if err := os.MkdirAll(filepath.Join(root, wt), 0o755); err != nil {
		t.Fatal(err)
	}
	created := now.Add(-30 * day)
	d.add("old", "exited", nil, nil, created, now.Add(-15*day))
	d.add("recent", "exited", nil, nil, created, now.Add(-13*day))
	d.add("session", "exited", nil, []map[string]string{{"Type": "bind", "Source": wt + "/data"}}, created,
		now.Add(-15*day))
	d.add("composeSession", "exited", map[string]string{composeWorkingDir: wt}, nil, created, now.Add(-15*day))
	d.add("never", "created", nil, nil, now.Add(-15*day), time.Time{})
	d.add("neverRecent", "created", nil, nil, now.Add(-day), time.Time{})
	d.add("paused", "paused", nil, nil, created, now.Add(-20*day))
	dockerPass(t, s)
	if cs, _ := d.removed(); !slices.Equal(cs, []string{"never v=1", "old v=1"}) {
		t.Errorf("removed %v, want [never v=1 old v=1]", cs)
	}
}

// A live session's stopped container is never the janitor's, even when its Compose directory is gone (the agent
// renamed the folder): by its bind mount, or by the vanished Compose directory itself lying in the session directory.
func TestJanitorDocker_liveSessionBeforeOrphan(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	wt := layout.Worktree(testPD, "demo", "toolkit")
	if err := os.MkdirAll(filepath.Join(root, wt), 0o755); err != nil {
		t.Fatal(err)
	}
	renamed := map[string]string{composeWorkingDir: layout.SessionDir(testPD, "demo") + "/renamed"}
	d.add("mounted", "exited", map[string]string{composeWorkingDir: "/gone/app"},
		[]map[string]string{{"Type": "bind", "Source": wt}}, now.Add(-30*day), now.Add(-time.Hour))
	d.add("renamed", "exited", renamed, nil, now.Add(-30*day), now.Add(-time.Hour))
	d.add("renamedOld", "exited", renamed, nil, now.Add(-30*day), now.Add(-20*day))
	dockerPass(t, s)
	if cs, _ := d.removed(); len(cs) != 0 {
		t.Errorf("removed %v", cs)
	}
}

// A network goes only after passes spanning two weeks saw no container, stopped ones included, attached: one attached
// in between starts over, one Docker reports a container in stays, one that vanished loses its entry; Docker's own
// networks are never asked for.
func TestJanitorDocker_removesUnusedNetworks(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	for _, name := range []string{"bridge", "host", "none"} {
		d.addNetwork("id-"+name, name)
	}
	d.addNetwork("n-stopped", "demo_default")
	d.addNetwork("n-old", "gone_default")
	d.addNetwork("n-sometimes", "ext")
	d.addNetwork("n-busy", "busy_default")
	d.addNetwork("n-vanish", "tmp_default")
	d.netContainers["n-busy"] = map[string]any{"c1": map[string]any{}}
	d.add("stack", "exited", nil, nil, now.Add(-day), now.Add(14*day)) // ends late enough to stay through the test
	d.attach("stack", "demo_default", "n-stopped")

	dockerPass(t, s)
	at := t0.Format(time.RFC3339)
	nets := stateFile(t, root).Networks
	if len(nets) != 4 || nets["n-old"].UnattachedSince != at || nets["n-vanish"].UnattachedSince != at {
		t.Errorf("state after the first pass %v", nets)
	}

	now = t0.Add(7 * day)
	d.add("runner", "exited", nil, nil, now, now)
	d.attach("runner", "ext", "n-sometimes")
	d.mu.Lock()
	d.networks = slices.DeleteFunc(d.networks, func(n map[string]any) bool { return n["Id"] == "n-vanish" })
	d.mu.Unlock()
	dockerPass(t, s)
	d.drop("runner")
	nets = stateFile(t, root).Networks
	if _, ok := nets["n-sometimes"]; ok || len(nets) != 2 {
		t.Errorf("state after n-sometimes was attached %v", nets)
	}

	now = t0.Add(15 * day)
	sum := dockerPass(t, s)
	_, gone, asked := d.requests()
	if !slices.Equal(gone, []string{"n-old"}) {
		t.Errorf("removed networks %v, want [n-old]", gone)
	}
	for _, id := range asked {
		if strings.HasPrefix(id, "id-") {
			t.Errorf("predefined network %s asked for", id)
		}
	}
	if !strings.HasPrefix(sum, "networks removed: 1; image prune: ") {
		t.Errorf("summary %q", sum)
	}
	nets = stateFile(t, root).Networks
	if len(nets) != 1 || nets["n-sometimes"].UnattachedSince != now.Format(time.RFC3339) {
		t.Errorf("state after the removal %v", nets)
	}
}

// A volume a live session's container referenced is never removed while that session directory exists, its clock
// stopped; once the directory is gone (archived) the clock starts and the volume goes two weeks later.
func TestJanitorDocker_liveSessionVolume(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	sessionDir := layout.SessionDir(testPD, "demo")
	wt := layout.Worktree(testPD, "demo", "toolkit")
	if err := os.MkdirAll(filepath.Join(root, wt), 0o755); err != nil {
		t.Fatal(err)
	}
	d.addVolume("demo_db", false, volumeDir(t, root, "demo_db", t0.Add(-30*day)))
	d.add("db", "running", map[string]string{composeWorkingDir: wt},
		[]map[string]string{{"Type": "volume", "Name": "demo_db"}}, now, time.Time{})
	dockerPass(t, s)
	if e := stateFile(t, root).Volumes["demo_db"]; e != (volumeEntry{SessionDir: sessionDir}) {
		t.Errorf("entry while referenced %+v", e)
	}

	d.drop("db") // docker compose down
	for _, at := range []time.Duration{day, 20 * day, 40 * day} {
		now = t0.Add(at)
		dockerPass(t, s)
	}
	if _, vs := d.removed(); len(vs) != 0 {
		t.Fatalf("live session's volume removed: %v", vs)
	}
	if e := stateFile(t, root).Volumes["demo_db"]; e != (volumeEntry{SessionDir: sessionDir}) {
		t.Errorf("entry while the session lives %+v", e)
	}

	if err := os.RemoveAll(filepath.Join(root, sessionDir)); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(41 * day)
	dockerPass(t, s)
	if e := stateFile(t, root).Volumes["demo_db"]; e != (volumeEntry{UnreferencedSince: now.Format(time.RFC3339)}) {
		t.Errorf("entry after the archive %+v", e)
	}
	now = t0.Add(56 * day)
	dockerPass(t, s)
	if _, vs := d.removed(); !slices.Equal(vs, []string{"demo_db"}) {
		t.Errorf("removed %v, want [demo_db]", vs)
	}
	if len(stateFile(t, root).Volumes) != 0 {
		t.Errorf("entries left %v", stateFile(t, root).Volumes)
	}
}

// A state file of another format starts empty and is rewritten in the current one.
func TestJanitorDocker_oldStateFormat(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	writeStateFile(t, root, `{"data":"2026-01-01T00:00:00Z"}`)
	d.addVolume("data", false, volumeDir(t, root, "data", t0.Add(-30*day)))
	dockerPass(t, s)
	if _, vs := d.removed(); len(vs) != 0 {
		t.Errorf("removed %v", vs)
	}
	if got := volumeState(t, root); len(got) != 1 || got["data"] != t0.Format(time.RFC3339) {
		t.Errorf("state %v", got)
	}
}

// A named volume no container references is recorded on the first pass and removed once two weeks passed; one
// referenced in between loses its entry and starts over; anonymous volumes are left to volume prune; an entry of a
// volume that is gone is dropped.
func TestJanitorDocker_removesUnusedVolumes(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	writeVolumeState(t, root, map[string]string{"ghost": "2026-01-01T00:00:00Z"})
	idle := t0.Add(-30 * day)
	d.addVolume("data", false, volumeDir(t, root, "data", idle))
	d.addVolume("back", false, volumeDir(t, root, "back", idle))
	d.addVolume("used", false, volumeDir(t, root, "used", idle))
	d.addVolume("anon", true, volumeDir(t, root, "anon", idle))
	d.add("holder", "running", nil, []map[string]string{{"Type": "volume", "Name": "used"}}, now, time.Time{})

	dockerPass(t, s)
	if _, vs := d.removed(); len(vs) != 0 {
		t.Errorf("first pass removed %v", vs)
	}
	at := t0.Format(time.RFC3339)
	if got := volumeState(t, root); len(got) != 2 || got["data"] != at || got["back"] != at {
		t.Errorf("state after the first pass %v", got)
	}

	now = t0.Add(7 * day)
	d.add("user", "running", nil, []map[string]string{{"Type": "volume", "Name": "back"}}, now, time.Time{})
	dockerPass(t, s)
	if got := volumeState(t, root); len(got) != 1 || got["data"] != at {
		t.Errorf("state after back was referenced %v", got)
	}
	d.mu.Lock()
	d.containers = slices.DeleteFunc(d.containers, func(c map[string]any) bool { return c["Id"] == "user" })
	d.mu.Unlock()

	now = t0.Add(15 * day)
	sum := dockerPass(t, s)
	if _, vs := d.removed(); !slices.Equal(vs, []string{"data"}) {
		t.Errorf("removed %v, want [data]", vs)
	}
	if !strings.HasPrefix(sum, "volumes removed: 1; image prune: ") {
		t.Errorf("summary %q", sum)
	}
	if got := volumeState(t, root); len(got) != 1 || got["back"] != now.Format(time.RFC3339) {
		t.Errorf("state after the removal %v", got)
	}
}

// A volume unreferenced for two weeks stays while its files show use (changed yesterday), and its entry starts over;
// one whose files nobody touched goes; a mountpoint that cannot be read or lies outside Docker's volume root stays.
func TestJanitorDocker_volumeFilesInUse(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	old := t0.Add(-15*day - time.Hour).Format(time.RFC3339)
	writeVolumeState(t, root, map[string]string{"fresh": old, "idle": old, "locked": old, "foreign": old})
	idle := t0.Add(-30 * day)
	fresh := volumeDir(t, root, "fresh", idle)
	if err := os.Chtimes(filepath.Join(root, fresh, "sub", "f"), idle, t0.Add(-day)); err != nil {
		t.Fatal(err)
	}
	d.addVolume("fresh", false, fresh)
	d.addVolume("idle", false, volumeDir(t, root, "idle", idle))
	d.addVolume("foreign", false, "/srv/elsewhere/foreign")
	want := []string{"fresh", "foreign"}
	if os.Geteuid() != 0 { // root reads it all the same
		locked := filepath.Join(root, volumeDir(t, root, "locked", idle))
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		d.addVolume("locked", false, dockerVolumeRoot+"/locked/_data")
		want = append(want, "locked")
	}
	dockerPass(t, s)
	if _, vs := d.removed(); !slices.Equal(vs, []string{"idle"}) {
		t.Errorf("removed %v, want [idle]", vs)
	}
	got := volumeState(t, root)
	if len(got) != len(want) {
		t.Errorf("state %v, want entries %v", got, want)
	}
	for _, name := range want {
		if got[name] != t0.Format(time.RFC3339) {
			t.Errorf("%s: entry %q, want it started over", name, got[name])
		}
	}
}

// With the user unit, only a mountpoint below the rootless daemon's volume root is walked; one below the rootful
// root counts as in use then. Without it, the other way round.
func TestVolumeInUse_rootless(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
	idle := t0.Add(-30 * day)
	rootless := volumeDirBelow(t, root, layout.AgentVolumeRoot, "db", idle)
	rootful := volumeDir(t, root, "db", idle)
	if !s.volumeInUse(rootless, t0) || s.volumeInUse(rootful, t0) {
		t.Errorf("rootful daemon: rootless volume walked or rootful one not")
	}
	writeDockerUserUnit(t, root)
	if s.volumeInUse(rootless, t0) || !s.volumeInUse(rootful, t0) || !s.volumeInUse(layout.AgentVolumeRoot, t0) {
		t.Errorf("rootless daemon: rootful volume walked, rootless one not, or the volume root itself walked")
	}
}

// With the user unit, the janitor prunes through the rootless daemon; its socket missing (right after a boot) is
// nothing to do, never the rootful daemon.
func TestJanitorDocker_rootless(t *testing.T) {
	rootless, rootful := newDockerObjects(t), newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, rootful, &now)
	writeDockerUserUnit(t, root)
	gone := map[string]string{composeWorkingDir: layout.Worktree(testPD, "old", "toolkit")}
	for _, d := range []*dockerObjects{rootless, rootful} {
		d.add("orphan", "exited", gone, nil, now.Add(-2*time.Hour), now.Add(-time.Hour))
	}
	s.rootlessSock = filepath.Join(root, "missing.sock")
	dockerPass(t, s)
	if cs, _ := rootful.removed(); len(cs) != 0 {
		t.Errorf("socket missing: rootful daemon pruned %v", cs)
	}
	s.rootlessSock = rootless.sock
	dockerPass(t, s)
	if cs, _ := rootless.removed(); !slices.Equal(cs, []string{"orphan v=1"}) {
		t.Errorf("rootless removed %v, want [orphan v=1]", cs)
	}
	if cs, _ := rootful.removed(); len(cs) != 0 {
		t.Errorf("rootful daemon pruned %v", cs)
	}
}

// A volume in use after all (409) loses its entry; one whose removal fails otherwise keeps it.
func TestJanitorDocker_volumeRemovalRefused(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	old := t0.Add(-15 * day).Format(time.RFC3339)
	writeVolumeState(t, root, map[string]string{"busy": old, "broken": old})
	d.addVolume("busy", false, volumeDir(t, root, "busy", t0.Add(-30*day)))
	d.addVolume("broken", false, volumeDir(t, root, "broken", t0.Add(-30*day)))
	d.volumeStatus["busy"] = http.StatusConflict
	d.volumeStatus["broken"] = http.StatusInternalServerError
	sum := dockerPass(t, s)
	if got := volumeState(t, root); len(got) != 1 || got["broken"] != old {
		t.Errorf("state %v, want broken only", got)
	}
	if strings.Contains(sum, "volumes removed") {
		t.Errorf("summary %q", sum)
	}
}

// A malformed state file starts empty and is rewritten.
func TestJanitorDocker_malformedVolumeState(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	writeStateFile(t, root, "{not json")
	d.addVolume("data", false, volumeDir(t, root, "data", t0.Add(-30*day)))
	dockerPass(t, s)
	if _, vs := d.removed(); len(vs) != 0 {
		t.Errorf("removed %v", vs)
	}
	if got := volumeState(t, root); len(got) != 1 || got["data"] != t0.Format(time.RFC3339) {
		t.Errorf("state %v", got)
	}
}

// The named volume of a container removed in the pass is unreferenced in the same pass.
func TestJanitorDocker_removedContainersVolume(t *testing.T) {
	d := newDockerObjects(t)
	now := t0
	s, root, _ := dockerJanitor(t, d, &now)
	d.addVolume("db", false, volumeDir(t, root, "db", t0.Add(-30*day)))
	d.add("orphan", "exited", map[string]string{composeWorkingDir: "/gone/app"},
		[]map[string]string{{"Type": "volume", "Name": "db"}}, now.Add(-day), now.Add(-time.Hour))
	dockerPass(t, s)
	if cs, _ := d.removed(); !slices.Equal(cs, []string{"orphan v=1"}) {
		t.Errorf("removed %v", cs)
	}
	if got := volumeState(t, root); len(got) != 1 || got["db"] != t0.Format(time.RFC3339) {
		t.Errorf("state %v", got)
	}
}

// No Docker socket: no container, network or volume step, no state file, no error; the CLI prunes still run.
func TestJanitorDocker_noSocket(t *testing.T) {
	now := t0
	s, root, _ := dockerJanitor(t, nil, &now)
	sum := dockerPass(t, s)
	if !strings.HasPrefix(sum, "image prune: ") {
		t.Errorf("summary %q", sum)
	}
	if _, err := os.Stat(filepath.Join(root, layout.JanitorDir)); !os.IsNotExist(err) {
		t.Errorf("janitor state made: %v", err)
	}
}

// treeAt makes dir with sub/f below it, everything last read and changed at at.
func treeAt(t *testing.T, dir string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "sub", "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, filepath.Join(dir, "sub"), dir} {
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// A directory whose name is not UTF-8 is walked like any other: an idle one leaves the volume unused, a fresh file in
// it counts.
func TestVolumeInUse_nameNotUTF8(t *testing.T) {
	now := t0
	s, root, _ := dockerJanitor(t, nil, &now)
	cutoff := t0.Add(-dockerStale)
	idle := t0.Add(-30 * day)
	for _, c := range []struct {
		name  string
		fresh bool
	}{{"idle", false}, {"fresh", true}} {
		mp := volumeDir(t, root, c.name, idle)
		dir := filepath.Join(root, mp, "bad-\xff\xfe")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Skipf("the filesystem refuses a name that is not UTF-8: %v", err)
		}
		file := filepath.Join(dir, "f")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := idle
		if c.fresh {
			at = t0.Add(-day)
		}
		for _, p := range []string{file, dir, filepath.Join(root, mp)} {
			if err := os.Chtimes(p, idle, idle); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(file, at, idle); err != nil {
			t.Fatal(err)
		}
		if got := s.volumeInUse(mp, cutoff); got != c.fresh {
			t.Errorf("%s: in use %v, want %v", c.name, got, c.fresh)
		}
	}
}

// A mountpoint reached through a link, in a component on the way or as the mountpoint itself, counts as in use and
// its target is not walked: the target trees are idle, so a walk through the link would report them unused. Plain
// volumes are judged by their files.
func TestVolumeInUse_linksRefused(t *testing.T) {
	now := t0
	s, root, logs := dockerJanitor(t, nil, &now)
	cutoff := t0.Add(-dockerStale)
	idle := t0.Add(-30 * day)
	vols := filepath.Join(root, dockerVolumeRoot)

	oldMP := volumeDir(t, root, "old", idle)
	freshMP := volumeDir(t, root, "fresh", idle)
	if err := os.Chtimes(filepath.Join(root, freshMP, "sub", "f"), idle, t0.Add(-day)); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(root, "srv", "outside")
	treeAt(t, filepath.Join(outside, "comp", "_data"), idle)
	if err := os.Symlink(filepath.Join(outside, "comp"), filepath.Join(vols, "comp")); err != nil {
		t.Fatal(err)
	}
	treeAt(t, filepath.Join(outside, "freshcomp", "_data"), idle)
	if err := os.Chtimes(filepath.Join(outside, "freshcomp", "_data", "sub", "f"), idle, t0.Add(-day)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "freshcomp"), filepath.Join(vols, "freshcomp")); err != nil {
		t.Fatal(err)
	}
	treeAt(t, filepath.Join(outside, "self"), idle)
	if err := os.MkdirAll(filepath.Join(vols, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "self"), filepath.Join(vols, "self", "_data")); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name, mp string
		want     bool
	}{
		{"old", oldMP, false},
		{"fresh", freshMP, true},
		{"component link", dockerVolumeRoot + "/comp/_data", true},
		{"component link, fresh target", dockerVolumeRoot + "/freshcomp/_data", true},
		{"mountpoint link", dockerVolumeRoot + "/self/_data", true},
	} {
		if got := s.volumeInUse(c.mp, cutoff); got != c.want {
			t.Errorf("%s: in use %v, want %v", c.name, got, c.want)
		}
	}
	if n := strings.Count(logs.String(), "mountpoint not opened"); n != 3 {
		t.Errorf("%d refusals logged, want 3:\n%s", n, logs)
	}
}
