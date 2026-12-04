package supervisor

import (
	"encoding/json"
	"path/filepath"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// projectsDoc is the content of layout.ProjectsFile.
type projectsDoc struct {
	Projects []flowdproto.ProjectRef `json:"projects"`
}

// writeProjects brings layout.ProjectsFile in line with the list flowd holds. No list held (no push carried one yet)
// leaves the file as it is. Serialized by its own mutex (projMu, not ghMu: gh's files and the project list are
// independent), and from the set held now, so two pushes never leave the older list behind; a failure leaves it owed
// (projectsOwed), and the next push retries it, newer or not.
func (s *Supervisor) writeProjects() error {
	s.projMu.Lock()
	defer s.projMu.Unlock()
	s.mu.Lock()
	held := s.envSet.Projects
	s.mu.Unlock()
	if held == nil {
		return nil
	}
	err := s.applyProjects(held)
	s.mu.Lock()
	s.projectsOwed = err != nil
	s.mu.Unlock()
	return err
}

func (s *Supervisor) applyProjects(held []flowdproto.ProjectRef) error {
	doc := projectsDoc{Projects: make([]flowdproto.ProjectRef, 0, len(held))}
	for _, p := range held {
		if p.Repos == nil {
			p.Repos = []flowdproto.RepoRef{}
		}
		doc.Projects = append(doc.Projects, p)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	dir, err := s.rootDir(layout.Run, 0o711)
	if err != nil {
		return err
	}
	return writeRootFile(filepath.Join(dir, filepath.Base(layout.ProjectsFile)), string(b)+"\n", 0o644)
}
