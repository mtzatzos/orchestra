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
	"github.com/mtzatzos/orchestra/internal/review"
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

// ArtifactDetail is an artifact with its content.
type ArtifactDetail struct {
	domain.Artifact
	// Patch is the difference to the version in the round PatchSince, or to the
	// start of the step if PatchSince is 0. It is only there on request.
	Patch      *string `json:"patch,omitempty"`
	PatchSince int     `json:"patch_since,omitempty"`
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

	handle("DELETE /api/tasks/{id}", withID(func(r *http.Request, id int64) (any, error) {
		return ok, s.control.DeleteTask(r.Context(), id, r.FormValue("discard") == "true")
	}))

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
	handle("GET /api/items/{id}/comments", withID(s.comments))
	handle("POST /api/items/{id}/comments", withID(s.addComment))
	handle("PUT /api/items/{id}/answer", withID(func(r *http.Request, id int64) (any, error) { return ok, s.saveAnswer(r, id) }))
	handle("PATCH /api/comments/{id}", withID(func(r *http.Request, id int64) (any, error) {
		var in struct {
			Body  *string             `json:"body"`
			State domain.CommentState `json:"state"`
		}
		if err := readJSON(r, &in); err != nil {
			return nil, err
		}
		if in.Body != nil && in.State == "" {
			return s.store.EditComment(r.Context(), id, *in.Body)
		}
		if in.State == domain.CommentResolved && in.Body == nil {
			return s.store.ResolveComment(r.Context(), id)
		}
		return nil, domain.Errorf(domain.Invalid, `give a new body, or the state "resolved"`)
	}))
	handle("DELETE /api/comments/{id}", withID(func(r *http.Request, id int64) (any, error) {
		return ok, s.store.DeleteComment(r.Context(), id)
	}))
	handle("GET /api/items/{id}/questions", withID(func(r *http.Request, id int64) (any, error) {
		return s.store.Questions(r.Context(), id)
	}))
	handle("POST /api/items/{id}/questions", withID(func(r *http.Request, id int64) (any, error) {
		var in struct {
			Body string `json:"body"`
		}
		if err := readJSON(r, &in); err != nil {
			return nil, err
		}
		return s.control.Ask(r.Context(), id, in.Body)
	}))
	handle("GET /api/items/{id}/expansion", withID(func(r *http.Request, id int64) (any, error) {
		return s.control.Expansions(r.Context(), id)
	}))
	handle("PUT /api/items/{id}/expansion", withID(func(r *http.Request, id int64) (any, error) {
		var in struct {
			Step    string         `json:"step"`
			Entries []domain.Entry `json:"entries"`
		}
		if err := readJSON(r, &in); err != nil {
			return nil, err
		}
		return ok, s.control.SaveExpansion(r.Context(), id, in.Step, in.Entries)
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
	a, err := s.store.Artifact(r.Context(), id, artifactID)
	if err != nil || r.FormValue("diff") != "prev" {
		return ArtifactDetail{Artifact: a}, err
	}
	out := ArtifactDetail{Artifact: a}
	previous, err := s.store.PreviousArtifact(r.Context(), a)
	if err != nil {
		return nil, err
	}
	if previous != nil {
		out.PatchSince = previous.Round
		if previous.Content != nil && a.Content != nil {
			patch := review.Patch(a.Path, *previous.Content, *a.Content)
			out.Patch = &patch
		}
		return out, nil
	}
	// The first version of the file: compare it with the start of the step.
	changes, err := s.store.Changes(r.Context(), id, a.Round)
	for _, c := range changes {
		if c.Path == a.Path {
			out.Patch = c.Patch
		}
	}
	return out, err
}

func (s *Server) round(ctx context.Context, itemID int64, round int) (out review.Round, err error) {
	if out.Artifacts, err = s.store.Artifacts(ctx, itemID, round); err == nil {
		out.Changes, err = s.store.Changes(ctx, itemID, round)
	}
	return out, err
}

func (s *Server) comments(r *http.Request, id int64) (any, error) {
	item, err := s.store.Item(r.Context(), id)
	if err != nil {
		return nil, err
	}
	comments, err := s.store.Comments(r.Context(), id)
	if err != nil || item.Run == nil {
		return comments, err
	}
	latest := item.Run.Round
	if item.Run.State.Active() {
		latest-- // this round has no result yet
	}
	rounds := map[int]review.Round{}
	load := func(n int) review.Round {
		if _, ok := rounds[n]; !ok && err == nil {
			rounds[n], err = s.round(r.Context(), id, n)
		}
		return rounds[n]
	}
	for i, c := range comments {
		if c.State != domain.CommentDraft && c.Round < latest {
			comments[i].Progress = review.Progress(c, load(c.Round), load(latest))
		}
	}
	return comments, err
}

func (s *Server) addComment(r *http.Request, id int64) (any, error) {
	var in struct {
		Path      string `json:"path"`
		LineStart int    `json:"line_start"`
		LineEnd   int    `json:"line_end"`
		Body      string `json:"body"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	item, err := s.inApproval(r.Context(), id)
	if err != nil {
		return nil, err
	}
	round, err := s.round(r.Context(), id, item.Run.Round)
	if err != nil {
		return nil, err
	}
	quote, err := round.Quote(in.Path, in.LineStart, in.LineEnd)
	if err != nil {
		return nil, err
	}
	return s.store.AddDraft(r.Context(), domain.Comment{ItemID: id, Round: item.Run.Round, Path: in.Path,
		LineStart: in.LineStart, LineEnd: in.LineEnd, Quote: quote, Body: in.Body, Author: "user"})
}

func (s *Server) inApproval(ctx context.Context, id int64) (domain.Item, error) {
	item, err := s.store.Item(ctx, id)
	if err == nil && item.State != domain.ItemAwaitingApproval {
		err = domain.Errorf(domain.Conflict, "work item %d does not wait for approval; its state is %s", id, item.State)
	}
	return item, err
}

// saveAnswer keeps the answer to a question that the agent asked in its result.
func (s *Server) saveAnswer(r *http.Request, id int64) error {
	var in struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	item, err := s.inApproval(r.Context(), id)
	if err != nil {
		return err
	}
	if item.Run.Result == nil || !slices.ContainsFunc(item.Run.Result.Questions, func(q domain.OpenQuestion) bool { return q.Question == in.Question }) {
		return domain.Errorf(domain.Invalid, "the agent did not ask this question in round %d", item.Run.Round)
	}
	return s.store.SaveAnswer(r.Context(), domain.Comment{ItemID: id, Round: item.Run.Round, Quote: in.Question, Body: in.Answer, Author: "user"})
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
