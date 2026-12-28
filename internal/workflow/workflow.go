// Package workflow reads the workflow files and turns their steps into the
// titles, prompts and entries of work items.
package workflow

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/mtzatzos/orchestra/internal/domain"
)

// SingleName is the built-in workflow of a plain work item.
const SingleName = "single"

// Single is the workflow of a plain work item: one step without a gate.
func Single(permissionMode, model string) domain.Workflow {
	return domain.Workflow{Name: SingleName, Description: "One agent, one step",
		Inputs: []domain.Input{{Name: "prompt", Type: "text", Label: "Prompt"}},
		Steps: []domain.Step{{ID: "main", Title: "{{task.title}}", Prompt: "{{input.prompt}}", Needs: []string{},
			Outputs: []string{}, Gate: domain.GateNone, PermissionMode: permissionMode, Model: model}}}
}

// Defaults fill in what a workflow does not set.
type Defaults struct {
	Model          string
	PermissionMode string
	ConductorModel string
	MaxRevisions   int
}

// The file* types are the YAML form of a workflow.
type file struct {
	Name        string     `yaml:"name"`
	Description string     `yaml:"description"`
	Input       fileInputs `yaml:"input"`
	Defaults    struct {
		Model          *string `yaml:"model"`
		PermissionMode *string `yaml:"permission_mode"`
	} `yaml:"defaults"`
	Conductor struct {
		Model            *string `yaml:"model"`
		MaxRevisions     *int    `yaml:"max_revisions"`
		AnswersQuestions bool    `yaml:"answers_questions"`
	} `yaml:"conductor"`
	Steps []fileStep `yaml:"steps"`
}

type fileStep struct {
	ID             string   `yaml:"id"`
	Title          string   `yaml:"title"`
	Prompt         string   `yaml:"prompt"`
	Needs          []string `yaml:"needs"`
	Model          *string  `yaml:"model"`
	PermissionMode *string  `yaml:"permission_mode"`
	Outputs        []string `yaml:"outputs"`
	Gate           string   `yaml:"gate"`
	Criteria       string   `yaml:"criteria"`
	ForEach        *struct {
		From     string `yaml:"from"`
		Split    string `yaml:"split"`
		Level    *int   `yaml:"level"`
		Parallel *int   `yaml:"parallel"`
	} `yaml:"for_each"`
}

// fileInputs keeps the order of the file, because the user sees a form.
type fileInputs []domain.Input

func (in *fileInputs) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("input must be a mapping from names to types")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		var v struct {
			Type  string `yaml:"type"`
			Label string `yaml:"label"`
		}
		if err := node.Content[i+1].Decode(&v); err != nil {
			return err
		}
		name := node.Content[i].Value
		if v.Type == "" {
			v.Type = "string"
		}
		if v.Label == "" {
			v.Label = name
		}
		*in = append(*in, domain.Input{Name: name, Type: v.Type, Label: v.Label})
	}
	return nil
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Parse reads and validates a workflow. The result has all the defaults filled
// in. exists tells whether a pattern matches a file of the repository; it can
// be nil when the repository is not known.
func Parse(text []byte, d Defaults, exists func(pattern string) bool) (domain.Workflow, error) {
	var f file
	decoder := yaml.NewDecoder(bytes.NewReader(text))
	decoder.KnownFields(true)
	if err := decoder.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("the file is empty")
		}
		return domain.Workflow{}, domain.Errorf(domain.Invalid, "%s", err)
	}
	p := parser{exists: exists}
	w := p.build(f, d)
	if len(p.problems) > 0 {
		return w, domain.Errorf(domain.Invalid, "%s", strings.Join(p.problems, "; "))
	}
	return w, nil
}

type parser struct {
	exists   func(string) bool
	problems []string
}

func (p *parser) problem(format string, args ...any) {
	p.problems = append(p.problems, fmt.Sprintf(format, args...))
}

// choose returns the first value that is set. A value that is set must not be empty.
func (p *parser) choose(what string, fallback string, values ...*string) string {
	for _, v := range values {
		if v != nil {
			if strings.TrimSpace(*v) == "" {
				p.problem("%s is empty", what)
			}
			return *v
		}
	}
	return fallback
}

func (p *parser) build(f file, d Defaults) domain.Workflow {
	w := domain.Workflow{Name: f.Name, Description: f.Description, Inputs: append([]domain.Input{}, f.Input...)}
	switch {
	case !idPattern.MatchString(f.Name):
		p.problem("name must have only letters, digits, - and _")
	case f.Name == SingleName:
		p.problem("the name %q is reserved", SingleName)
	}
	for _, in := range f.Input {
		if !idPattern.MatchString(in.Name) {
			p.problem("input %q must have only letters, digits, - and _", in.Name)
		}
		if in.Type != "text" && in.Type != "string" {
			p.problem("input %s has the unknown type %q; use text or string", in.Name, in.Type)
		}
	}
	w.Conductor = domain.Conductor{Model: p.choose("conductor.model", d.ConductorModel, f.Conductor.Model),
		MaxRevisions: d.MaxRevisions, AnswersQuestions: f.Conductor.AnswersQuestions}
	if n := f.Conductor.MaxRevisions; n != nil {
		if w.Conductor.MaxRevisions = *n; *n < 0 {
			p.problem("conductor.max_revisions must be 0 or more")
		}
	}
	if len(f.Steps) == 0 {
		p.problem("there are no steps")
	}
	for i, s := range f.Steps {
		w.Steps = append(w.Steps, p.step(s, f, d))
		if s.Needs == nil && i > 0 {
			w.Steps[i].Needs = []string{f.Steps[i-1].ID}
		}
	}
	p.checkGraph(w)
	return w
}

func (p *parser) step(s fileStep, f file, d Defaults) domain.Step {
	out := domain.Step{ID: s.ID, Title: s.Title, Prompt: s.Prompt, Criteria: s.Criteria, Gate: domain.Gate(s.Gate),
		Needs: append([]string{}, s.Needs...), Outputs: append([]string{}, s.Outputs...)}
	name := "step " + s.ID
	if !idPattern.MatchString(s.ID) {
		p.problem("step ID %q must have only letters, digits, - and _", s.ID)
	}
	if out.Title == "" {
		out.Title = s.ID
	}
	if strings.TrimSpace(s.Prompt) == "" {
		p.problem("%s has no prompt", name)
	}
	out.Model = p.choose(name+": model", d.Model, s.Model, f.Defaults.Model)
	out.PermissionMode = p.choose(name+": permission_mode", d.PermissionMode, s.PermissionMode, f.Defaults.PermissionMode)
	switch out.Gate {
	case "":
		out.Gate = domain.GateNone
	case domain.GateNone, domain.GateConductor:
	case domain.GateHuman:
		if len(s.Outputs) == 0 {
			p.problem("%s has a human gate, thus it must have outputs", name)
		}
	default:
		p.problem("%s has the unknown gate %q; use none, human or conductor", name, s.Gate)
	}
	for _, pattern := range out.Outputs {
		if err := checkPattern(pattern); err != nil {
			p.problem("%s: output %q %s", name, pattern, err)
		}
	}
	if e := s.ForEach; e != nil {
		out.ForEach = &domain.ForEach{From: e.From, Split: e.Split, Level: 2}
		if e.Level != nil {
			out.ForEach.Level = *e.Level
		}
		if out.ForEach.Level < 1 || out.ForEach.Level > 6 {
			p.problem("%s: for_each.level must be 1 to 6", name)
		}
		if err := checkPattern(e.From); err != nil {
			p.problem("%s: for_each.from %q %s", name, e.From, err)
		}
		if !slices.Contains(splits, e.Split) {
			p.problem("%s: for_each.split must be one of %s", name, strings.Join(splits, ", "))
		}
		if e.Parallel != nil && *e.Parallel != 1 {
			p.problem("%s: for_each.parallel can only be 1 in this version", name)
		}
	}
	p.checkVariables(name, out, f)
	return out
}

func (p *parser) checkVariables(name string, s domain.Step, f file) {
	known := map[string]bool{"task.id": true, "task.title": true, "task.slug": true}
	for _, in := range f.Input {
		known["input."+in.Name] = true
	}
	if s.ForEach != nil {
		known["item.index"], known["item.title"], known["item.body"] = true, true, true
	}
	for _, m := range variable.FindAllStringSubmatch(s.Title+"\n"+s.Prompt, -1) {
		if !known[m[1]] {
			p.problem("%s uses the unknown variable {{%s}}", name, m[1])
		}
	}
}

// checkGraph checks the relations between the steps.
func (p *parser) checkGraph(w domain.Workflow) {
	seen := map[string]bool{}
	for _, s := range w.Steps {
		if seen[s.ID] {
			p.problem("step ID %s is used more than one time", s.ID)
		}
		seen[s.ID] = true
	}
	for _, s := range w.Steps {
		for _, n := range s.Needs {
			if !seen[n] {
				p.problem("step %s needs the unknown step %q", s.ID, n)
			}
		}
	}
	if len(p.problems) > 0 {
		return
	}
	for _, s := range w.Steps {
		before := Ancestors(w, s.ID)
		if before[s.ID] {
			p.problem("step %s needs itself through a cycle", s.ID)
			return
		}
		if s.ForEach != nil && !p.canExist(w, before, s.ForEach.From) {
			p.problem("step %s: no earlier step has an output that can make %q", s.ID, s.ForEach.From)
		}
	}
}

func (p *parser) canExist(w domain.Workflow, before map[string]bool, from string) bool {
	for _, s := range w.Steps {
		if before[s.ID] {
			for _, pattern := range s.Outputs {
				if pattern == from || Match(pattern, from) {
					return true
				}
			}
		}
	}
	return p.exists == nil || p.exists(from)
}

// Ancestors gives the steps that must be complete before a step starts.
func Ancestors(w domain.Workflow, id string) map[string]bool {
	out := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if s := w.StepOf(id); s != nil {
			for _, n := range s.Needs {
				if !out[n] {
					out[n] = true
					visit(n)
				}
			}
		}
	}
	visit(id)
	return out
}

// --- patterns ---

func checkPattern(pattern string) error {
	switch {
	case strings.TrimSpace(pattern) == "":
		return errors.New("is empty")
	case filepath.IsAbs(pattern) || slices.Contains(strings.Split(pattern, "/"), ".."):
		return errors.New("must be relative to the worktree")
	}
	return nil
}

// Match reports whether a path matches a glob pattern. "**" matches directories
// of any depth, as in git. A "*" in the path matches only a "*" in the pattern.
func Match(pattern, path string) bool {
	var re strings.Builder
	re.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			re.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(pattern[i:], "**"):
			re.WriteString(".*")
			i++
		case pattern[i] == '*':
			re.WriteString("[^/]*")
		case pattern[i] == '?':
			re.WriteString("[^/]")
		default:
			re.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	ok, err := regexp.MatchString(re.String()+"$", path)
	return err == nil && ok
}

// --- files ---

// Info describes a workflow file for the picker.
type Info struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Origin is "project" or "user".
	Origin string `json:"origin"`
	Path   string `json:"path"`
	// Error tells why the file cannot be used.
	Error    string          `json:"error,omitempty"`
	Workflow domain.Workflow `json:"workflow"`
}

// Library finds the workflow files of a project and of the user.
type Library struct {
	// UserDir contains the workflows for all projects.
	UserDir  string
	Defaults Defaults
}

// List reads the workflows that a project can use. A file of the project wins
// over a file of the user with the same name. Files with errors are included.
func (l Library) List(repo string, exists func(string) bool) ([]Info, error) {
	out, taken := []Info{}, map[string]bool{}
	for _, dir := range [][2]string{{"project", filepath.Join(repo, ".orchestra", "workflows")}, {"user", l.UserDir}} {
		entries, err := os.ReadDir(dir[1])
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			name, isYAML := strings.CutSuffix(e.Name(), ".yaml")
			if e.IsDir() || !isYAML || taken[name] {
				continue
			}
			taken[name] = true
			info := Info{Name: name, Origin: dir[0], Path: filepath.Join(dir[1], e.Name())}
			text, err := os.ReadFile(info.Path)
			if err == nil {
				info.Workflow, err = Parse(text, l.Defaults, exists)
			}
			if err == nil && info.Workflow.Name != name {
				err = fmt.Errorf("the name in the file is %q, but the file name is %s.yaml", info.Workflow.Name, name)
			}
			if err != nil {
				info.Error = err.Error()
			}
			info.Description = info.Workflow.Description
			out = append(out, info)
		}
	}
	return out, nil
}

// Find reads one workflow that a project can use.
func (l Library) Find(repo, name string, exists func(string) bool) (domain.Workflow, error) {
	infos, err := l.List(repo, exists)
	if err != nil {
		return domain.Workflow{}, err
	}
	for _, i := range infos {
		if i.Name == name {
			if i.Error != "" {
				return i.Workflow, domain.Errorf(domain.Invalid, "workflow %s: %s", name, i.Error)
			}
			return i.Workflow, nil
		}
	}
	return domain.Workflow{}, domain.Errorf(domain.NotFound, "workflow %q does not exist; orc looks in .orchestra/workflows of the project and in %s", name, l.UserDir)
}
