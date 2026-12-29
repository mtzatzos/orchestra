package api

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

type fakeControl struct {
	wakes int
	reply domain.Reply
}

func (f *fakeControl) Reply(_ context.Context, _ int64, r domain.Reply) error {
	f.reply = r
	return nil
}
func (f *fakeControl) Cancel(context.Context, int64) error {
	return domain.Errorf(domain.Conflict, "no")
}
func (f *fakeControl) Retry(context.Context, int64, string) error          { return nil }
func (f *fakeControl) Approve(context.Context, int64) error                { return nil }
func (f *fakeControl) RequestChanges(context.Context, int64, string) error { return nil }
func (f *fakeControl) Ask(_ context.Context, id int64, body string) (domain.Question, error) {
	return domain.Question{ItemID: id, Body: body, State: domain.QuestionOpen}, nil
}
func (f *fakeControl) Expansions(context.Context, int64) ([]domain.Expansion, error) { return nil, nil }
func (f *fakeControl) SaveExpansion(context.Context, int64, string, []domain.Entry) error {
	return nil
}
func (f *fakeControl) CancelTask(context.Context, int64) error { return nil }
func (f *fakeControl) DeleteTask(_ context.Context, _ int64, discard bool) error {
	if !discard {
		return domain.Errorf(domain.Uncommitted, "not committed")
	}
	return nil
}
func (f *fakeControl) RetryTask(context.Context, int64) error { return nil }
func (f *fakeControl) CleanUp(context.Context, int64) error   { return nil }
func (f *fakeControl) Wake()                                  { f.wakes++ }
func (f *fakeControl) Status() domain.Status {
	return domain.Status{Modes: []string{"manual", "plan"}, PermissionMode: "manual"}
}
func (f *fakeControl) Capture(context.Context, domain.BlockRef, string) (string, error) {
	return "screen", nil
}

func newServer(t *testing.T) (*httptest.Server, *fakeControl) {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	control := &fakeControl{}
	srv := httptest.NewServer(New(s, control, workflow.Library{UserDir: t.TempDir(), Defaults: workflow.Defaults{PermissionMode: "manual"}}, fstest.MapFS{"index.html": {Data: []byte("<html>ui")}}).Handler(control))
	t.Cleanup(func() { srv.Close(); s.Close() })
	return srv, control
}

func call(t *testing.T, srv *httptest.Server, method, path, body string, headers ...string) (int, string) {
	t.Helper()
	r, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
		if headers[i] == "Host" {
			r.Host = headers[i+1]
		}
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	return dir
}

func TestRoutes(t *testing.T) {
	srv, control := newServer(t)
	dir := repo(t)
	const item = `{"project":"p","title":"t","prompt":"do","source":"ui"`
	steps := []struct {
		method, path, body string
		code               int
		contains           string
	}{
		{"GET", "/api/items", "", 200, "[]"},
		{"POST", "/api/projects", `{"name":"p","repo_path":"relative"}`, 400, "absolute"},
		{"POST", "/api/projects", `{"name":"p","repo_path":"` + dir + `","base_branch":"nope"}`, 400, "nope"},
		{"POST", "/api/projects", `{"name":"p","repo_path":"` + dir + `"}`, 200, `"base_branch":"main"`},
		{"POST", "/api/projects", `{"name":"p","repo_path":"` + dir + `"}`, 409, "exists already"},
		{"POST", "/api/items", item + `,"permission_mode":"nope"}`, 400, "permission mode"},
		{"POST", "/api/items", item + `,"typo":1}`, 400, "typo"},
		{"POST", "/api/items", item + `}`, 200, `"permission_mode":"manual"`},
		{"GET", "/api/items?state=queued&project=p", "", 200, `"title":"t"`},
		{"GET", "/api/items?state=nope", "", 400, "unknown state"},
		{"GET", "/api/items/1", "", 200, `"runs":[]`},
		{"GET", "/api/items/1/events", "", 200, `"created"`},
		{"GET", "/api/items/1/terminal", "", 404, "no terminal"},
		{"GET", "/api/items/99", "", 404, `"code":"not_found"`},
		{"GET", "/api/items/x", "", 400, "not an ID"},
		{"POST", "/api/items/1/reply", `{"keys":["1"]}`, 200, "ok"},
		{"POST", "/api/items/1/cancel", "", 409, `"code":"conflict"`},
		{"DELETE", "/api/projects/1", "", 409, "queued or active"},
		{"GET", "/api/nope", "", 404, "does not exist"},
		{"GET", "/", "", 200, "<html>ui"},
	}
	for _, s := range steps {
		if code, out := call(t, srv, s.method, s.path, s.body); code != s.code || !strings.Contains(out, s.contains) {
			t.Errorf("%s %s %s: %d %s", s.method, s.path, s.body, code, out)
		}
	}
	if control.wakes != 1 || len(control.reply.Keys) != 1 {
		t.Errorf("control %+v", control)
	}
}

func TestTaskRoutes(t *testing.T) {
	srv, _ := newServer(t)
	dir := repo(t)
	os.MkdirAll(filepath.Join(dir, ".orchestra", "workflows"), 0o755)
	const w = "name: w\\ninput: {idea: {type: text}}\\nsteps:\\n  - {id: a, prompt: '{{input.idea}}', outputs: [x.md], gate: human}\\n  - {id: b, prompt: p"
	text := strings.ReplaceAll(w, "\\n", "\n")
	os.WriteFile(filepath.Join(dir, ".orchestra", "workflows", "w.yaml"), []byte(text+"}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".orchestra", "workflows", "bad.yaml"), []byte("name: bad\nsteps: [{id: a, prompt: p, permission_mode: nope}]"), 0o644)
	for _, s := range []struct {
		method, path, body string
		code               int
		contains           string
	}{
		{"POST", "/api/projects", `{"name":"p","repo_path":"` + dir + `"}`, 200, ""},
		{"GET", "/api/workflows?project=p", "", 200, `"origin":"project"`},
		{"GET", "/api/workflows?project=p", "", 200, `unknown permission mode`},
		{"GET", "/api/workflows?project=q", "", 400, "not registered"},
		{"POST", "/api/workflows/validate", `{"text":"` + w + `}"}`, 200, `"needs":["a"]`},
		{"POST", "/api/workflows/validate", `{"text":"` + w + `, gate: x}"}`, 400, "unknown gate"},
		{"POST", "/api/tasks", `{"project":"p","workflow":"nope","title":"t","source":"ui"}`, 404, "nope"},
		{"POST", "/api/tasks", `{"project":"p","workflow":"bad","title":"t","source":"ui"}`, 400, "permission mode"},
		{"POST", "/api/tasks", `{"project":"p","workflow":"w","title":"t","source":"ui"}`, 400, "idea is empty"},
		{"POST", "/api/tasks", `{"project":"p","workflow":"w","title":"t","input":{"idea":"i"},"source":"ui"}`, 200, `"state":"blocked"`},
		{"GET", "/api/tasks", "", 200, `"step_id":"b"`},
		{"GET", "/api/tasks?state=done", "", 200, "[]"},
		{"GET", "/api/tasks?state=x", "", 400, "unknown state"},
		{"GET", "/api/tasks/1", "", 200, `"prompt":"i"`},
		{"GET", "/api/tasks/9", "", 404, "does not exist"},
		{"GET", "/api/tasks/1/events", "", 200, `"created"`},
		{"GET", "/api/items/1/artifacts", "", 200, `"artifacts":[]`},
		{"GET", "/api/items/1/changes?round=1", "", 200, `"files":[]`},
		{"GET", "/api/items/1/changes?round=x", "", 400, "not a round"},
		{"GET", "/api/items/1/artifacts/3", "", 404, "no artifact"},
		{"POST", "/api/items/1/approve", "", 200, "ok"},
		{"POST", "/api/items/1/request-changes", `{"comment":"x"}`, 200, "ok"},
		{"POST", "/api/tasks/1/cancel", "", 200, "ok"},
	} {
		if code, out := call(t, srv, s.method, s.path, s.body); code != s.code || !strings.Contains(out, s.contains) {
			t.Errorf("%s %s %s: %d %s", s.method, s.path, s.body, code, out)
		}
	}
}

func TestOnlyLocalRequests(t *testing.T) {
	srv, _ := newServer(t)
	for _, headers := range [][]string{
		{"Host", "evil.example"},
		{"Origin", "https://evil.example"},
		{"Sec-Fetch-Site", "cross-site"},
	} {
		if code, _ := call(t, srv, "POST", "/api/items/1/retry", "", headers...); code != 403 {
			t.Errorf("%v: %d", headers, code)
		}
	}
	if code, _ := call(t, srv, "POST", "/api/items/1/reply", `{"text":"x"}`, "Content-Type", "text/plain"); code != 400 {
		t.Errorf("text/plain: %d", code)
	}
	if code, _ := call(t, srv, "POST", "/api/items/1/retry", "", "Origin", srv.URL); code != 200 {
		t.Errorf("same origin: %d", code)
	}
}

func TestStream(t *testing.T) {
	srv, _ := newServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/stream", nil)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	lines := bufio.NewScanner(res.Body)
	lines.Scan() // the client is connected
	call(t, srv, "POST", "/api/projects", `{"name":"p","repo_path":"`+repo(t)+`"}`)
	call(t, srv, "POST", "/api/items", `{"project":"p","title":"t","prompt":"do","source":"ui"}`)
	var got []string
	for len(got) < 2 && lines.Scan() {
		if name, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
			got = append(got, name)
		}
	}
	if strings.Join(got, " ") != "item.created event.appended" {
		t.Errorf("events %v", got)
	}
}
