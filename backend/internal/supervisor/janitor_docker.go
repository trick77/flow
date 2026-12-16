package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"time"

	"github.com/trick77/flow/internal/layout"
)

// dockerStale is how long a stopped container or a named volume no container references stays before the janitor
// removes it.
const dockerStale = 14 * 24 * time.Hour

// janitorNow is the janitor's clock for Docker's containers and volumes; a var for tests.
var janitorNow = time.Now

// dockerListWait bounds one Docker listing or inspection of the janitor.
const dockerListWait = 5 * time.Second

// volumesMax limits the read of a volume listing, as allContainersMax does the containers'.
const volumesMax = 64 << 20

// activeContainer reports whether a container in state is up: running, restarting or paused. The janitor never
// touches one.
func activeContainer(state string) bool {
	return state == "running" || state == "restarting" || state == "paused"
}

// dockerPruned counts what pruneDockerObjects removed.
type dockerPruned struct {
	containers, volumes, networks int
}

// pruneDockerObjects removes stopped containers, named volumes and networks nobody needs any more, through the Docker
// Engine API, with the janitor's Docker state (layout.JanitorDocker) for what Docker does not keep. No Docker socket
// is nothing to do. A container listing that fails, or session directories that cannot be read, leave everything
// alone: the references and the session ties come from them.
func (s *Supervisor) pruneDockerObjects(ctx context.Context) dockerPruned {
	sock := s.activeDockerSock()
	if _, err := os.Stat(sock); errors.Is(err, fs.ErrNotExist) {
		return dockerPruned{}
	}
	hc := dockerClient(sock, dockerListWait)
	cs, err := listContainers(ctx, hc, true)
	if err != nil {
		s.o.Log.Warn("janitor: listing docker containers", "err", err)
		return dockerPruned{}
	}
	live, err := s.liveSessionDirs()
	if err != nil {
		s.o.Log.Warn("janitor: session directories unreadable, docker left alone", "err", err)
		return dockerPruned{}
	}
	now := janitorNow()
	removed := s.pruneContainers(ctx, hc, cs, live, now)
	left := slices.DeleteFunc(slices.Clone(cs), func(c container) bool { return removed[c.ID] })
	st, dirty := s.readDockerState()
	next := dockerState{Volumes: st.Volumes, Networks: st.Networks}
	var p dockerPruned
	p.containers = len(removed)
	if nets, ok := s.pruneNetworks(ctx, hc, left, st.Networks, now, &p.networks); ok {
		next.Networks = nets
	}
	if vols, ok := s.pruneVolumes(ctx, hc, left, live, st.Volumes, now, &p.volumes); ok {
		next.Volumes = vols
	}
	if dirty || !next.equal(st) {
		if err := s.writeDockerState(next); err != nil {
			s.o.Log.Warn("janitor: writing docker state", "err", err)
		}
	}
	return p
}

// pruneContainers removes every stopped container (never one activeContainer) not tied to a live session directory
// (liveContainer: its Compose directory or a bind mount lies in one, the Compose directory gone or not) that is an
// orphan, its Compose directory gone, or stale, ended more than dockerStale ago. Matched by directory only, never by
// Compose project name: sessions of one repository share it. Removed without force, so a container started since the
// listing stays (Docker refuses it); anonymous volumes go with the container (v=1). The IDs removed.
func (s *Supervisor) pruneContainers(ctx context.Context, hc *http.Client, cs []container, live [][]string,
	now time.Time) map[string]bool {
	del := dockerClient(s.activeDockerSock(), dockerDeleteWait)
	removed := map[string]bool{}
	for _, c := range cs {
		if c.ID == "" || activeContainer(c.State) || liveContainer(c, live) {
			continue
		}
		why := "orphan"
		if !s.composeDirGone(c) {
			ended, err := containerEnded(ctx, hc, c.ID)
			if err != nil {
				s.o.Log.Warn("janitor: inspecting docker container", "container", c.ID, "err", err)
				continue
			}
			if now.Sub(ended) <= dockerStale {
				continue
			}
			why = "stale"
		}
		err := deleteContainer(ctx, del, c.ID, false, true)
		if errors.Is(err, errContainerConflict) {
			s.o.Log.Debug("janitor: docker container in use, skipped", "container", c.ID)
			continue
		}
		if err != nil {
			s.o.Log.Warn("janitor: removing docker container", "container", c.ID, "err", err)
			continue
		}
		s.o.Log.Info("janitor: docker container removed", "container", c.ID, "state", c.State, "why", why)
		removed[c.ID] = true
	}
	return removed
}

// composeDirGone reports whether c is of a Compose project whose directory no longer exists. Only a directory
// certainly gone counts: one that cannot be checked is not.
func (s *Supervisor) composeDirGone(c container) bool {
	wd := c.Labels[composeWorkingDir]
	if wd == "" || !path.IsAbs(wd) {
		return false
	}
	_, err := os.Lstat(s.p(path.Clean(wd)))
	return errors.Is(err, fs.ErrNotExist)
}

// liveSessionDirs are the session directories that exist (layout.SessionDir of every project directory below
// layout.Work, and every chat's layout.ChatDir below layout.Chats: a chat is a session directory too), each in the
// forms sessionDirs gives.
func (s *Supervisor) liveSessionDirs() ([][]string, error) {
	projects, err := os.ReadDir(s.p(layout.Work))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out [][]string
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		names, err := os.ReadDir(s.p(layout.SessionsRoot(p.Name())))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			if n.IsDir() {
				out = append(out, s.sessionDirs(layout.SessionDir(p.Name(), n.Name())))
			}
		}
	}
	chats, err := os.ReadDir(s.p(layout.Chats))
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, c := range chats {
		if c.IsDir() {
			out = append(out, s.sessionDirs(layout.ChatDir(c.Name())))
		}
	}
	return out, nil
}

// liveContainer reports whether c belongs to one of the live session directories (sessionContainer): those go with
// their session's archive.
func liveContainer(c container, live [][]string) bool {
	for _, dirs := range live {
		if sessionContainer(c, dirs...) {
			return true
		}
	}
	return false
}

// containerEnded is when the container id last ended (GET /containers/<id>/json State.FinishedAt), its creation for
// one never started.
func containerEnded(ctx context.Context, hc *http.Client, id string) (time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/"+url.PathEscape(id)+"/json",
		nil)
	if err != nil {
		return time.Time{}, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return time.Time{}, fmt.Errorf("docker: inspect container %s: %s", id, resp.Status)
	}
	var ci containerInspect
	if err := json.NewDecoder(io.LimitReader(resp.Body, runningContainersMax)).Decode(&ci); err != nil {
		return time.Time{}, fmt.Errorf("docker: inspect container %s: %w", id, err)
	}
	if ended := ci.State.FinishedAt; !ended.IsZero() && ended.Year() > 1 {
		return ended, nil
	}
	if ci.Created.IsZero() {
		return time.Time{}, fmt.Errorf("docker: inspect container %s: no creation time", id)
	}
	return ci.Created, nil
}

// dockerState is the janitor's record of what Docker does not keep (layout.JanitorDocker): per named volume since when
// no container references it and the session directory a container that referenced it belonged to, per network id
// since when no container is attached. Entries exist only for volumes and networks Docker lists.
type dockerState struct {
	Volumes  map[string]volumeEntry  `json:"volumes"`
	Networks map[string]networkEntry `json:"networks"`
}

// volumeEntry: UnreferencedSince (RFC 3339) is set while no container references the volume and the clock runs;
// SessionDir (sandbox-absolute layout.SessionDir) is the live session directory a referencing container belonged to.
type volumeEntry struct {
	UnreferencedSince string `json:"unreferencedSince,omitempty"`
	SessionDir        string `json:"sessionDir,omitempty"`
}

// networkEntry: UnattachedSince (RFC 3339) is when the janitor first saw no container of any state attached.
type networkEntry struct {
	UnattachedSince string `json:"unattachedSince"`
}

func (st dockerState) equal(o dockerState) bool {
	return maps.Equal(st.Volumes, o.Volumes) && maps.Equal(st.Networks, o.Networks)
}

// pruneVolumes removes every named volume no container referenced for dockerStale and none of whose files was read
// or changed in that time (volumeInUse); the volumes' next state, false (state kept as it was) when the listing
// fails. n counts the removed. A volume a container of a live session directory referenced (containerSessionDir)
// remembers that directory: while it exists the volume is never removed and its clock does not run; once it is gone
// (the session archived) the clock starts. A volume referenced again loses its clock, one whose files were used
// starts over; one that is gone loses its entry, so the state holds at most the volumes that exist. Anonymous volumes
// are volume prune's.
func (s *Supervisor) pruneVolumes(ctx context.Context, hc *http.Client, cs []container, live [][]string,
	prev map[string]volumeEntry, now time.Time, n *int) (map[string]volumeEntry, bool) {
	vols, err := listVolumes(ctx, hc)
	if err != nil {
		s.o.Log.Warn("janitor: listing docker volumes", "err", err)
		return nil, false
	}
	refs := map[string]string{} // volume name → session directory of a referencing container, "" for none
	for _, c := range cs {
		dir := containerSessionDir(c, live)
		for _, m := range c.Mounts {
			if m.Type == "volume" && m.Name != "" && refs[m.Name] == "" {
				refs[m.Name] = dir
			}
		}
	}
	stamp := now.UTC().Format(time.RFC3339)
	next := map[string]volumeEntry{}
	del := dockerClient(s.activeDockerSock(), dockerDeleteWait)
	for _, v := range vols {
		if _, anon := v.Labels[anonymousVolume]; anon || v.Name == "" {
			continue
		}
		e := prev[v.Name]
		if dir, referenced := refs[v.Name]; referenced {
			if dir != "" {
				e.SessionDir = dir
			}
			if e.UnreferencedSince = ""; e != (volumeEntry{}) {
				next[v.Name] = e
			}
			continue
		}
		if e.SessionDir != "" {
			if s.dirExists(e.SessionDir) {
				next[v.Name] = volumeEntry{SessionDir: e.SessionDir}
			} else {
				next[v.Name] = volumeEntry{UnreferencedSince: stamp} // archived: the clock starts
			}
			continue
		}
		at, err := time.Parse(time.RFC3339, e.UnreferencedSince)
		if err != nil {
			next[v.Name] = volumeEntry{UnreferencedSince: stamp}
			continue
		}
		if now.Sub(at) <= dockerStale {
			next[v.Name] = e
			continue
		}
		// References are seen only at pass time: a volume used by short-lived containers in between shows in its
		// files' times. In use starts over.
		if s.volumeInUse(v.Mountpoint, now.Add(-dockerStale)) {
			next[v.Name] = volumeEntry{UnreferencedSince: stamp}
			continue
		}
		status, err := deleteVolume(ctx, del, v.Name)
		switch {
		case err != nil:
			s.o.Log.Warn("janitor: removing docker volume", "volume", v.Name, "err", err)
			next[v.Name] = e
		case status/100 == 2:
			s.o.Log.Info("janitor: docker volume removed", "volume", v.Name)
			*n++
		case status == http.StatusNotFound, status == http.StatusConflict:
			// Gone already, or in use after all: either way not unused since the entry.
		default:
			s.o.Log.Warn("janitor: removing docker volume", "volume", v.Name, "status", status)
			next[v.Name] = e
		}
	}
	return next, true
}

// containerSessionDir is the live session directory c belongs to (its Compose directory or a bind mount lies there),
// as its layout path; "" for none.
func containerSessionDir(c container, live [][]string) string {
	for _, dirs := range live {
		if sessionContainer(c, dirs...) {
			return dirs[0]
		}
	}
	return ""
}

// dirExists reports whether the sandbox-absolute dir exists; one that cannot be checked counts as existing.
func (s *Supervisor) dirExists(dir string) bool {
	_, err := os.Lstat(s.p(dir))
	return !errors.Is(err, fs.ErrNotExist)
}

// readDockerState reads layout.JanitorDocker; dirty when the file was there but unreadable, malformed or of another
// format, which starts empty and is rewritten.
func (s *Supervisor) readDockerState() (st dockerState, dirty bool) {
	f, err := openNoFollow(s.p(layout.JanitorDocker))
	if errors.Is(err, fs.ErrNotExist) {
		return dockerState{}, false
	}
	if err != nil {
		s.o.Log.Warn("janitor: docker state unreadable, starting empty", "err", err)
		return dockerState{}, true
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(io.LimitReader(f, volumesMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		s.o.Log.Warn("janitor: docker state malformed, starting empty", "err", err)
		return dockerState{}, true
	}
	return st, false
}

// writeDockerState replaces layout.JanitorDocker (root 0600 in root's 0700 layout.JanitorDir) atomically.
func (s *Supervisor) writeDockerState(st dockerState) error {
	if _, err := s.rootDir(layout.JanitorDir, 0o700); err != nil {
		return err
	}
	if st.Volumes == nil {
		st.Volumes = map[string]volumeEntry{}
	}
	if st.Networks == nil {
		st.Networks = map[string]networkEntry{}
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeRootFile(s.p(layout.JanitorDocker), string(b)+"\n", 0o600)
}

// errVolumeInUse stops volumeInUse's walk at the first entry used recently or unreadable.
var errVolumeInUse = errors.New("volume in use")

// volumeInUse reports whether a volume's files at mountpoint were changed or read after cutoff: the first entry
// (the mountpoint itself included) with a newer mtime, or a newer atime for anything but a directory, ends the walk.
// A directory's atime does not count: listing it, this walk included, moves it. Links are never followed. Only a
// mountpoint below the volume root of the daemon in use (dockerVolumes) is walked; any other (another driver) and one
// that cannot be read count as in use. The walk runs as root in a tree the agent may control: the mountpoint is opened
// without following a link in any component (one there counts as in use) and walked from that directory, never by its
// path.
func (s *Supervisor) volumeInUse(mountpoint string, cutoff time.Time) bool {
	mp, root := path.Clean(mountpoint), s.dockerVolumes()
	if !path.IsAbs(mountpoint) || mp == root || !pathAtOrBelow(mp, root) {
		return true
	}
	r, err := openRootNoFollow(s.p("/"), mp)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.o.Log.Warn("janitor: docker volume mountpoint not opened, kept", "mountpoint", mp, "err", err)
		}
		return true
	}
	defer func() { _ = r.Close() }()
	info, err := r.Stat(".")
	if err != nil || info.ModTime().After(cutoff) {
		return true
	}
	return walkInUse(r, cutoff) != nil
}

// walkInUse is volumeInUse's walk below the directory dir: every entry is judged by its Lstat through dir, and a
// directory is entered through dir (OpenRoot) only when what was opened is the directory judged, so a link swapped in
// is never walked. Names are used as the bytes they are (fs.FS would refuse one that is not UTF-8). The first entry
// used after cutoff, or one that cannot be read, ends the walk with an error.
func walkInUse(dir *os.Root, cutoff time.Time) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		info, err := dir.Lstat(n)
		if err != nil {
			return err
		}
		if info.ModTime().After(cutoff) || !info.IsDir() && accessTime(info).After(cutoff) {
			return errVolumeInUse
		}
		if !info.IsDir() {
			continue
		}
		sub, err := dir.OpenRoot(n)
		if err != nil {
			return err
		}
		got, err := sub.Stat(".")
		if err == nil && !os.SameFile(info, got) {
			err = fmt.Errorf("%w: a directory replaced while walked", errVolumeInUse)
		}
		if err == nil {
			err = walkInUse(sub, cutoff)
		}
		_ = sub.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// predefinedNetworks are Docker's own networks, never removed.
var predefinedNetworks = map[string]bool{"bridge": true, "host": true, "none": true}

// pruneNetworks removes every network the janitor saw with no container of cs (any state) attached at passes
// spanning dockerStale and Docker reports no container in; the networks' next state, false (state kept as it was)
// when the listing fails. n counts the removed. A network attached again, or gone, loses its entry. Not docker
// network prune: that counts only running containers, so a stopped stack would lose its network and fail to start;
// nor by creation time alone: a network used now and then (external, docker run --network) must survive the gaps.
func (s *Supervisor) pruneNetworks(ctx context.Context, hc *http.Client, cs []container,
	prev map[string]networkEntry, now time.Time, n *int) (map[string]networkEntry, bool) {
	var nets []dockerNetwork
	if err := dockerGet(ctx, hc, "/networks", volumesMax, &nets); err != nil {
		s.o.Log.Warn("janitor: listing docker networks", "err", err)
		return nil, false
	}
	attached := map[string]bool{}
	for _, c := range cs {
		for name, n := range c.NetworkSettings.Networks {
			attached[name] = true
			if n.NetworkID != "" {
				attached[n.NetworkID] = true
			}
		}
	}
	stamp := now.UTC().Format(time.RFC3339)
	next := map[string]networkEntry{}
	del := dockerClient(s.activeDockerSock(), dockerDeleteWait)
	for _, nw := range nets {
		if nw.ID == "" || predefinedNetworks[nw.Name] || attached[nw.Name] || attached[nw.ID] {
			continue
		}
		e, ok := prev[nw.ID]
		at, err := time.Parse(time.RFC3339, e.UnattachedSince)
		if !ok || err != nil {
			next[nw.ID] = networkEntry{UnattachedSince: stamp}
			continue
		}
		if now.Sub(at) <= dockerStale {
			next[nw.ID] = e
			continue
		}
		var detail dockerNetwork
		if err := dockerGet(ctx, hc, "/networks/"+url.PathEscape(nw.ID), runningContainersMax, &detail); err != nil {
			s.o.Log.Warn("janitor: inspecting docker network", "network", nw.Name, "err", err)
			next[nw.ID] = e
			continue
		}
		if len(detail.Containers) > 0 {
			continue // attached after all: starts over
		}
		status, err := dockerDelete(ctx, del, "/networks/"+url.PathEscape(nw.ID))
		switch {
		case err != nil:
			s.o.Log.Warn("janitor: removing docker network", "network", nw.Name, "err", err)
			next[nw.ID] = e
		case status/100 == 2:
			s.o.Log.Info("janitor: docker network removed", "network", nw.Name)
			*n++
		case status == http.StatusNotFound, status == http.StatusForbidden, status == http.StatusConflict:
			// Gone already, or Docker's own or in use after all: starts over.
		default:
			s.o.Log.Warn("janitor: removing docker network", "network", nw.Name, "status", status)
			next[nw.ID] = e
		}
	}
	return next, true
}

// listVolumes is GET /volumes.
func listVolumes(ctx context.Context, hc *http.Client) ([]dockerVolume, error) {
	var body struct {
		Volumes []dockerVolume `json:"Volumes"`
	}
	if err := dockerGet(ctx, hc, "/volumes", volumesMax, &body); err != nil {
		return nil, err
	}
	return body.Volumes, nil
}

// deleteVolume is DELETE /volumes/<name>: the status Docker answers (409 while a container uses it).
func deleteVolume(ctx context.Context, hc *http.Client, name string) (int, error) {
	return dockerDelete(ctx, hc, "/volumes/"+url.PathEscape(name))
}

// dockerGet is GET p on the Engine API, its JSON answer (read up to limit bytes) decoded into v.
func dockerGet(ctx context.Context, hc *http.Client, p string, limit int64, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+p, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("docker: GET %s: %s", p, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(v); err != nil {
		return fmt.Errorf("docker: GET %s: %w", p, err)
	}
	return nil
}

// dockerDelete is DELETE p on the Engine API: the status Docker answers.
func dockerDelete(ctx context.Context, hc *http.Client, p string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://docker"+p, nil)
	if err != nil {
		return 0, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("docker: DELETE %s: %w", p, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}
