package api

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/gitx"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

// TaskDetail is a task with its work items in pipeline order.
type TaskDetail struct {
	domain.Task
	Items []domain.Item `json:"items"`
}

// NewTask is the request to create a task.
type NewTask struct {
	Project  string            `json:"project"`
	Workflow string            `json:"workflow"`
	Title    string            `json:"title"`
	Input    map[string]string `json:"input"`
	Priority int               `json:"priority"`
	Source   string            `json:"source"`
}

// RoundArtifacts are the artifacts of one round, without their content.
type RoundArtifacts struct {
	Round     int               `json:"round"`
	Artifacts []domain.Artifact `json:"artifacts"`
}

// RoundChanges is the code change of one round.
type RoundChanges struct {
	Round int                 `json:"round"`
	Files []domain.FileChange `json:"files"`
}

func (s *Server) taskRoutes(handle func(string, func(*http.Request) (any, error))) {
	ok := map[string]bool{"ok": true}
	action := func(f func(context.Context, int64) error) func(*http.Request) (any, error) {
		return withID(func(r *http.Request, id int64) (any, error) { return ok, f(r.Context(), id) })
	}

	handle("GET /api/workflows", func(r *http.Request) (any, error) {
		p, err := s.projectNamed(r.Context(), r.FormValue("project"))
		if err != nil {
			return nil, err
		}
		infos, err := s.workflows.List(p.RepoPath, inRepo(r.Context(), p))
		for i := range infos {
			if err := s.checkModes(infos[i].Workflow); err != nil && infos[i].Error == "" {
				infos[i].Error = err.Error()
			}
		}
		return infos, err
	})
	handle("POST /api/workflows/validate", s.validateWorkflow)
	handle("GET /api/tasks", func(r *http.Request) (any, error) {
		state := domain.TaskState(r.FormValue("state"))
		if state != "" && !slices.Contains(domain.TaskStates, state) {
			return nil, domain.Errorf(domain.Invalid, "unknown state %q", state)
		}
		tasks, err := s.store.Tasks(r.Context(), state, r.FormValue("project"))
		if err != nil {
			return nil, err
		}
		items, err := s.store.Items(r.Context(), "", r.FormValue("project"))
		if err != nil {
			return nil, err
		}
		slices.SortFunc(items, func(a, b domain.Item) int { return cmp.Or(a.Position-b.Position, cmp.Compare(a.ID, b.ID)) })
		byTask := map[int64][]domain.Item{}
		for _, i := range items {
			byTask[i.TaskID] = append(byTask[i.TaskID], i)
		}
		out := make([]TaskDetail, len(tasks))
		for i, t := range tasks {
			out[i] = TaskDetail{Task: t, Items: append([]domain.Item{}, byTask[t.ID]...)}
		}
		return out, nil
	})
	handle("POST /api/tasks", s.addTask)
	handle("GET /api/tasks/{id}", withID(func(r *http.Request, id int64) (any, error) { return s.taskDetail(r.Context(), id) }))
	handle("GET /api/tasks/{id}/events", withID(func(r *http.Request, id int64) (any, error) {
		if _, err := s.store.Task(r.Context(), id); err != nil {
			return nil, err
		}
		return s.store.TaskEvents(r.Context(), id)
	}))
	handle("POST /api/tasks/{id}/cancel", action(func(ctx context.Context, id int64) error { return s.control.CancelTask(ctx, id) }))
	handle("POST /api/tasks/{id}/retry", action(func(ctx context.Context, id int64) error { return s.control.RetryTask(ctx, id) }))
	handle("POST /api/tasks/{id}/cleanup", action(func(ctx context.Context, id int64) error { return s.control.CleanUp(ctx, id) }))

	handle("GET /api/items/{id}/artifacts", s.withRound(func(r *http.Request, id int64, round int) (any, error) {
		artifacts, err := s.store.Artifacts(r.Context(), id, round)
		for i := range artifacts {
			artifacts[i].Content = nil
		}
		return RoundArtifacts{Round: round, Artifacts: artifacts}, err
	}))
	handle("GET /api/items/{id}/artifacts/{artifact}", withID(s.artifact))
	handle("GET /api/items/{id}/changes", s.withRound(func(r *http.Request, id int64, round int) (any, error) {
		files, err := s.store.Changes(r.Context(), id, round)
		return RoundChanges{Round: round, Files: files}, err
	}))
	handle("POST /api/items/{id}/approve", action(func(ctx context.Context, id int64) error { return s.control.Approve(ctx, id) }))
	handle("POST /api/items/{id}/request-changes", withID(func(r *http.Request, id int64) (any, error) {
		var in struct {
			Comment string `json:"comment"`
		}
		if err := readOptionalJSON(r, &in); err != nil {
			return nil, err
		}
		return ok, s.control.RequestChanges(r.Context(), id, in.Comment)
	}))
}

// withRound reads the round from the query. The default is the latest round.
func (s *Server) withRound(f func(*http.Request, int64, int) (any, error)) func(*http.Request) (any, error) {
	return withID(func(r *http.Request, id int64) (any, error) {
		item, err := s.store.Item(r.Context(), id)
		if err != nil {
			return nil, err
		}
		round := 0
		if item.Run != nil {
			round = item.Run.Round
		}
		if text := r.FormValue("round"); text != "" {
			if round, err = strconv.Atoi(text); err != nil {
				return nil, domain.Errorf(domain.Invalid, "%q is not a round", text)
			}
		}
		return f(r, id, round)
	})
}

func (s *Server) artifact(r *http.Request, id int64) (any, error) {
	artifactID, err := strconv.ParseInt(r.PathValue("artifact"), 10, 64)
	if err != nil {
		return nil, domain.Errorf(domain.Invalid, "%q is not an artifact ID", r.PathValue("artifact"))
	}
	return s.store.Artifact(r.Context(), id, artifactID)
}

func (s *Server) taskDetail(ctx context.Context, id int64) (TaskDetail, error) {
	task, err := s.store.Task(ctx, id)
	if err != nil {
		return TaskDetail{}, err
	}
	items, err := s.store.TaskItems(ctx, id)
	return TaskDetail{Task: task, Items: items}, err
}

func (s *Server) addTask(r *http.Request) (any, error) {
	var in NewTask
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	p, err := s.projectNamed(r.Context(), in.Project)
	if err != nil {
		return nil, err
	}
	w, err := s.workflows.Find(p.RepoPath, in.Workflow, inRepo(r.Context(), p))
	if err == nil {
		err = s.checkModes(w)
	}
	if err != nil {
		return nil, err
	}
	task, err := s.store.CreateTask(r.Context(), store.NewTask{Project: p.Name, Title: in.Title, Workflow: w, Input: in.Input,
		Priority: in.Priority, Source: in.Source})
	if err != nil {
		return nil, err
	}
	s.control.Wake()
	return s.taskDetail(r.Context(), task.ID)
}

func (s *Server) validateWorkflow(r *http.Request) (any, error) {
	var in struct {
		Text    string `json:"text"`
		Project string `json:"project"` // optional
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var exists func(string) bool
	if in.Project != "" {
		p, err := s.projectNamed(r.Context(), in.Project)
		if err != nil {
			return nil, err
		}
		exists = inRepo(r.Context(), p)
	}
	w, err := workflow.Parse([]byte(in.Text), s.workflows.Defaults, exists)
	if err == nil {
		err = s.checkModes(w)
	}
	return w, err
}

func (s *Server) checkModes(w domain.Workflow) error {
	modes := s.control.Status().Modes
	for _, step := range w.Steps {
		if !slices.Contains(modes, step.PermissionMode) {
			return domain.Errorf(domain.Invalid, "step %s has the unknown permission mode %q; use one of %s", step.ID, step.PermissionMode, strings.Join(modes, ", "))
		}
	}
	return nil
}

func (s *Server) projectNamed(ctx context.Context, name string) (domain.Project, error) {
	projects, err := s.store.Projects(ctx)
	if err != nil {
		return domain.Project{}, err
	}
	for _, p := range projects {
		if p.Name == name {
			return p, nil
		}
	}
	return domain.Project{}, domain.Errorf(domain.Invalid, "project %q is not registered", name)
}

// inRepo tells whether a pattern matches a file in the repository now.
func inRepo(ctx context.Context, p domain.Project) func(string) bool {
	return func(pattern string) bool {
		files, err := gitx.Files(ctx, p.RepoPath, pattern)
		return err == nil && len(files) > 0
	}
}
