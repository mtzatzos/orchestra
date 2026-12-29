// Package api serves the HTTP API, the event stream and the web UI.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/gitx"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

// Controller changes the state of runs. The control loop implements it.
type Controller interface {
	Reply(ctx context.Context, itemID int64, r domain.Reply) error
	Cancel(ctx context.Context, itemID int64) error
	Retry(ctx context.Context, itemID int64, model string) error
	Approve(ctx context.Context, itemID int64) error
	RequestChanges(ctx context.Context, itemID int64, note string) error
	Expansions(ctx context.Context, itemID int64) ([]domain.Expansion, error)
	SaveExpansion(ctx context.Context, itemID int64, step string, entries []domain.Entry) error
	Ask(ctx context.Context, itemID int64, body string) (domain.Question, error)
	CancelTask(ctx context.Context, taskID int64) error
	RetryTask(ctx context.Context, taskID int64) error
	CleanUp(ctx context.Context, taskID int64) error
	DeleteTask(ctx context.Context, taskID int64, discard bool) error
	Wake()
	Status() domain.Status
}

// Terminal reads the terminal of a run.
type Terminal interface {
	Capture(ctx context.Context, b domain.BlockRef, format string) (string, error)
}

// Server is the HTTP side of orc.
type Server struct {
	store     *store.Store
	control   Controller
	terminal  Terminal
	workflows workflow.Library
	ui        fs.FS
	hub       hub
	stop      chan struct{} // closed when a client asks the server to stop
	stopOnce  sync.Once
}

// Stopping is the answer to a stop request.
type Stopping struct {
	PID int `json:"pid"`
}

// StopRequested is closed when a client asks the server to stop.
func (s *Server) StopRequested() <-chan struct{} { return s.stop }

// ItemDetail is a work item with all its runs.
type ItemDetail struct {
	domain.Item
	Runs []domain.Run `json:"runs"`
}

// TerminalContent is a capture of a terminal.
type TerminalContent struct {
	Format  string `json:"format"`
	Content string `json:"content"`
}

// New makes a server and connects it to the changes of the store.
func New(s *store.Store, terminal Terminal, workflows workflow.Library, ui fs.FS) *Server {
	srv := &Server{stop: make(chan struct{}), store: s, terminal: terminal, workflows: workflows, ui: ui, hub: hub{clients: map[chan []byte]struct{}{}}}
	s.OnChange(srv.announce)
	return srv
}

// PublishStatus sends the status of the loop to the browsers.
func (s *Server) PublishStatus(status domain.Status) { s.hub.send("status.updated", status) }

func (s *Server) announce(c store.Change) {
	if c.Deleted {
		s.hub.send("task.deleted", map[string]int64{"id": c.TaskID})
		return
	}
	if c.Comment != nil {
		s.hub.send("comment.updated", c.Comment)
		return
	}
	if c.Question != nil {
		s.hub.send("question.updated", c.Question)
		return
	}
	item, err := s.store.Item(context.Background(), c.ItemID)
	if err != nil {
		slog.Error("cannot announce a change", "item", c.ItemID, "error", err)
		return
	}
	if item.Kind == domain.KindConductor {
		return // only its decision is of interest, in the timeline of its target
	}
	name := "item.updated"
	if c.Created {
		name = "item.created"
	}
	s.hub.send(name, item)
	if item.Run != nil {
		s.hub.send("run.updated", item.Run)
	}
	if c.Event != nil {
		s.hub.send("event.appended", c.Event)
	}
	task, err := s.taskDetail(context.Background(), c.TaskID)
	if err != nil {
		slog.Error("cannot announce a change", "task", c.TaskID, "error", err)
		return
	}
	name = "task.updated"
	if c.Created {
		name = "task.created"
	}
	s.hub.send(name, task)
}

// Handler returns the routes. All the requests must come from this machine and
// not from the page of another site.
func (s *Server) Handler(control Controller) http.Handler {
	s.control = control
	mux := http.NewServeMux()
	handle := func(pattern string, f func(*http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
			out, err := f(r)
			if err != nil {
				writeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, out)
		})
	}
	ok := map[string]bool{"ok": true}

	handle("GET /api/health", func(*http.Request) (any, error) { return ok, nil })
	handle("GET /api/status", func(*http.Request) (any, error) { return s.control.Status(), nil })
	handle("GET /api/projects", func(r *http.Request) (any, error) { return s.store.Projects(r.Context()) })
	handle("POST /api/projects", s.addProject)
	handle("DELETE /api/projects/{id}", withID(func(r *http.Request, id int64) (any, error) {
		return ok, s.store.RemoveProject(r.Context(), id)
	}))
	handle("GET /api/items", func(r *http.Request) (any, error) {
		state := domain.ItemState(r.FormValue("state"))
		if state != "" && !slices.Contains(domain.ItemStates, state) {
			return nil, domain.Errorf(domain.Invalid, "unknown state %q", state)
		}
		return s.store.Items(r.Context(), state, r.FormValue("project"))
	})
	handle("POST /api/items", s.addItem)
	handle("GET /api/items/{id}", withID(func(r *http.Request, id int64) (any, error) {
		item, err := s.store.Item(r.Context(), id)
		if err != nil {
			return nil, err
		}
		runs, err := s.store.Runs(r.Context(), id)
		return ItemDetail{Item: item, Runs: runs}, err
	}))
	handle("GET /api/items/{id}/events", withID(func(r *http.Request, id int64) (any, error) {
		if _, err := s.store.Item(r.Context(), id); err != nil {
			return nil, err
		}
		return s.store.Events(r.Context(), id)
	}))
	handle("GET /api/items/{id}/terminal", withID(s.capture))
	handle("POST /api/items/{id}/reply", withID(func(r *http.Request, id int64) (any, error) {
		var reply domain.Reply
		if err := readJSON(r, &reply); err != nil {
			return nil, err
		}
		return ok, s.control.Reply(r.Context(), id, reply)
	}))
	handle("POST /api/items/{id}/cancel", withID(func(r *http.Request, id int64) (any, error) {
		return ok, s.control.Cancel(r.Context(), id)
	}))
	handle("POST /api/items/{id}/retry", withID(func(r *http.Request, id int64) (any, error) {
		var in struct {
			Model string `json:"model"`
		}
		if err := readOptionalJSON(r, &in); err != nil {
			return nil, err
		}
		return ok, s.control.Retry(r.Context(), id, strings.TrimSpace(in.Model))
	}))
	s.taskRoutes(handle)
	handle("POST /api/stop", func(*http.Request) (any, error) {
		s.stopOnce.Do(func() { close(s.stop) })
		return Stopping{PID: os.Getpid()}, nil
	})
	mux.Handle("GET /api/stream", &s.hub)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, domain.Errorf(domain.NotFound, "%s %s does not exist", r.Method, r.URL.Path))
	})
	mux.Handle("/", s.webUI())
	return onlyLocal(mux)
}

func (s *Server) addProject(r *http.Request) (any, error) {
	in := struct {
		Name       string `json:"name"`
		RepoPath   string `json:"repo_path"`
		BaseBranch string `json:"base_branch"`
	}{}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || in.RepoPath == "" {
		return nil, domain.Errorf(domain.Invalid, "name and repo_path are necessary")
	}
	if !strings.HasPrefix(in.RepoPath, "/") {
		return nil, domain.Errorf(domain.Invalid, "repo_path must be absolute")
	}
	if in.BaseBranch == "" {
		in.BaseBranch = "main"
	}
	root, err := gitx.Root(r.Context(), in.RepoPath, in.BaseBranch)
	if err != nil {
		return nil, domain.Errorf(domain.Invalid, "%s", err)
	}
	if err := gitx.Exclude(r.Context(), root, mailbox.Replaced, mailbox.Exclude...); err != nil {
		return nil, err
	}
	return s.store.AddProject(r.Context(), in.Name, root, in.BaseBranch)
}

func (s *Server) addItem(r *http.Request) (any, error) {
	var in store.NewItem
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	status := s.control.Status()
	if in.PermissionMode == "" {
		in.PermissionMode = status.PermissionMode
	}
	if !slices.Contains(status.Modes, in.PermissionMode) {
		return nil, domain.Errorf(domain.Invalid, "unknown permission mode %q; use one of %s", in.PermissionMode, strings.Join(status.Modes, ", "))
	}
	if in.Model == "" {
		in.Model = s.workflows.Defaults.Model
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, domain.Errorf(domain.Invalid, "the prompt is empty")
	}
	item, err := s.store.CreateItem(r.Context(), in)
	if err == nil {
		s.control.Wake()
	}
	return item, err
}

func (s *Server) capture(r *http.Request, id int64) (any, error) {
	format := r.FormValue("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "html" {
		return nil, domain.Errorf(domain.Invalid, "the format must be text or html")
	}
	item, err := s.store.Item(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if item.Run == nil || item.Run.Block == nil {
		return nil, domain.Errorf(domain.NotFound, "work item %d has no terminal", id)
	}
	content, err := s.terminal.Capture(r.Context(), *item.Run.Block, format)
	return TerminalContent{Format: format, Content: content}, err
}

func (s *Server) webUI() http.Handler {
	files := http.FileServerFS(s.ui)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := fs.Stat(s.ui, "index.html"); err != nil {
			http.Error(w, "This orc was built without the web UI. Run: make build", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		files.ServeHTTP(w, r)
	})
}

// onlyLocal stops the attacks that a web page can make on a local server
// without authentication: requests across sites, and DNS rebinding.
func onlyLocal(next http.Handler) http.Handler {
	crossOrigin := http.NewCrossOriginProtection()
	crossOrigin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusForbidden, "forbidden", "requests from other sites are not permitted")
	}))
	protected := crossOrigin.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		ip := net.ParseIP(strings.Trim(host, "[]"))
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			writeProblem(w, http.StatusForbidden, "forbidden", "the Host header must name this machine, for example 127.0.0.1")
			return
		}
		protected.ServeHTTP(w, r)
	})
}

func withID(f func(*http.Request, int64) (any, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return nil, domain.Errorf(domain.Invalid, "%q is not an ID", r.PathValue("id"))
		}
		return f(r, id)
	}
}

func readJSON(r *http.Request, into any) error {
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
		return domain.Errorf(domain.Invalid, "the Content-Type must be application/json")
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return domain.Errorf(domain.Invalid, "cannot read the request: %s", err)
	}
	return nil
}

// readOptionalJSON accepts a request without a body.
func readOptionalJSON(r *http.Request, into any) error {
	if r.ContentLength == 0 {
		return nil
	}
	return readJSON(r, into)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("cannot write a response", "error", err)
	}
}

// Problem is the body of each error response.
type Problem struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeProblem(w http.ResponseWriter, status int, code, message string) {
	var p Problem
	p.Error.Code, p.Error.Message = code, message
	writeJSON(w, status, p)
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := domain.CodeOf(err)
	switch code {
	case domain.NotFound:
		status = http.StatusNotFound
	case domain.Conflict, domain.Uncommitted:
		status = http.StatusConflict
	case domain.Invalid:
		status = http.StatusBadRequest
	default:
		code = "internal"
		if !errors.Is(err, context.Canceled) {
			slog.Error("request failed", "error", err)
		}
	}
	writeProblem(w, status, string(code), fmt.Sprint(err))
}
