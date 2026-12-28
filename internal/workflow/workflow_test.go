package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mtzatzos/orchestra/internal/domain"
)

const openspec = `
name: openspec
input:
  idea: { type: text, label: "What do you want to build?" }
defaults: { model: sonnet, permission_mode: manual }
conductor: { model: opus }
steps:
  - id: propose
    model: opus
    prompt: "Propose {{input.idea}}"
    outputs: [openspec/changes/*/proposal.md, openspec/changes/*/tasks.md]
    gate: human
  - id: implement
    title: "Implement: {{item.title}}"
    needs: [propose]
    for_each: { from: openspec/changes/*/tasks.md, split: markdown_sections }
    prompt: "{{ item.index }} {{item.title}} {{item.body}}"
    gate: conductor
  - id: archive
    prompt: Archive.
`

var defaults = Defaults{Model: "base", PermissionMode: "plan", MaxRevisions: 2}

func TestParse(t *testing.T) {
	w, err := Parse([]byte(openspec), defaults, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, i, a := w.Steps[0], w.Steps[1], w.Steps[2]
	if p.Model != "opus" || p.Title != "propose" || p.PermissionMode != "manual" || len(p.Needs) != 0 || p.Gate != domain.GateHuman {
		t.Errorf("propose %+v", p)
	}
	if i.Model != "sonnet" || i.ForEach.Level != 2 {
		t.Errorf("implement %+v", i)
	}
	if strings.Join(a.Needs, ",") != "implement" || a.Gate != domain.GateNone {
		t.Errorf("archive %+v", a)
	}
	if w.Conductor.Model != "opus" || w.Conductor.MaxRevisions != 2 || w.Inputs[0].Label != "What do you want to build?" {
		t.Errorf("workflow %+v", w)
	}
}

func TestParseReportsProblems(t *testing.T) {
	step := func(more string) string { return "name: x\nsteps:\n  - {id: a, prompt: p" + more + "}\n" }
	for text, want := range map[string]string{
		"":                 "empty",
		"name: x":          "no steps",
		"name: x\ntypo: 1": "typo",
		"name: single\nsteps: [{id: a, prompt: p}]":                 "reserved",
		step(", gate: human"):                                       "must have outputs",
		step(", gate: maybe"):                                       "unknown gate",
		step(`, model: ""`):                                         "model is empty",
		step(", needs: [b]"):                                        "unknown step",
		step(", needs: [a]"):                                        "cycle",
		step(", title: '{{item.title}}'"):                           "unknown variable",
		step("}\n  - {id: a, prompt: p"):                            "more than one time",
		step(", outputs: [../x]"):                                   "relative to the worktree",
		step(", for_each: {from: a.md, split: lines, parallel: 2}"): "parallel",
		step(", for_each: {from: a.md, split: words}"):              "split must be one of",
	} {
		if _, err := Parse([]byte(text), defaults, nil); err == nil || !strings.Contains(err.Error(), want) || domain.CodeOf(err) != domain.Invalid {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
	source := []byte(step(", for_each: {from: 'docs/*.md', split: lines}"))
	if _, err := Parse(source, defaults, func(string) bool { return false }); err == nil {
		t.Error("accepted a source that nothing makes")
	}
	if _, err := Parse(source, defaults, func(p string) bool { return p == "docs/*.md" }); err != nil {
		t.Error(err)
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"a/*/b.md", "a/x/b.md", true}, {"a/*/b.md", "a/x/y/b.md", false}, {"a/**/*.md", "a/b.md", true},
		{"a/**/*.md", "a/x/y/b.md", true}, {"a/**", "a/x/y", true}, {"a.md", "axmd", false}, {"a/**/*.md", "a/*/b.md", true},
	} {
		if Match(c.pattern, c.path) != c.want {
			t.Errorf("%s %s", c.pattern, c.path)
		}
	}
}

func TestRenderDoesNotExpandValues(t *testing.T) {
	task := domain.Task{ID: 7, Title: "Add {{item.body}}", Input: map[string]string{"idea": "{{task.id}}"}}
	got := Render("{{input.idea}} {{ task.title }} {{task.id}} {{item.index}}", task, 2, domain.Entry{Body: "b"})
	if got != "{{task.id}} Add {{item.body}} 7 2" {
		t.Errorf("%q", got)
	}
}

func TestSplit(t *testing.T) {
	tasks := "# Tasks\nintro\n\n## 1. Setup ##\n\n- [ ] 1.1 a\n### Detail\n```\n## not a heading\n```\n## 2. Build\n- [x] 2.1 b\n  more\n- [ ] 2.2 c\nplain\n"
	for _, c := range []struct {
		each domain.ForEach
		text string
		want string
	}{
		{domain.ForEach{Split: "markdown_sections", Level: 2}, tasks,
			"1. Setup=- [ ] 1.1 a\n### Detail\n```\n## not a heading\n```|2. Build=- [x] 2.1 b\n  more\n- [ ] 2.2 c\nplain"},
		{domain.ForEach{Split: "checklist"}, tasks, "1.1 a=|2.1 b=  more|2.2 c="},
		{domain.ForEach{Split: "lines"}, "a\r\n\n b \n", "a=|b="},
		{domain.ForEach{Split: "json"}, `[{"title":"a","body":"x"}]`, "a=x"},
	} {
		got, err := Split(c.each, c.text)
		var parts []string
		for _, e := range got {
			parts = append(parts, e.Title+"="+e.Body)
		}
		if err != nil || strings.Join(parts, "|") != c.want {
			t.Errorf("%s: %q %v", c.each.Split, strings.Join(parts, "|"), err)
		}
	}
	for _, text := range []string{"", "[]", `{"title":1}`, `[{"body":"x"}]`} {
		if _, err := Split(domain.ForEach{Split: "json"}, text); err == nil {
			t.Errorf("accepted %q", text)
		}
	}
}

func TestLibrary(t *testing.T) {
	repo, user := t.TempDir(), t.TempDir()
	project := filepath.Join(repo, ".orchestra", "workflows")
	os.MkdirAll(project, 0o755)
	text := func(name, about string) []byte {
		return []byte("name: " + name + "\ndescription: " + about + "\nsteps: [{id: a, prompt: p}]\n")
	}
	os.WriteFile(filepath.Join(project, "x.yaml"), text("x", "project"), 0o644)
	os.WriteFile(filepath.Join(user, "x.yaml"), text("x", "user"), 0o644)
	os.WriteFile(filepath.Join(user, "y.yaml"), text("z", "user"), 0o644)
	l := Library{UserDir: user, Defaults: defaults}
	infos, err := l.List(repo, nil)
	if err != nil || len(infos) != 2 || infos[0].Description != "project" || !strings.Contains(infos[1].Error, "file name") {
		t.Errorf("%+v %v", infos, err)
	}
	if _, err := l.Find(repo, "y", nil); domain.CodeOf(err) != domain.Invalid {
		t.Errorf("a workflow with an error: %v", err)
	}
	if _, err := l.Find(repo, "nope", nil); domain.CodeOf(err) != domain.NotFound {
		t.Errorf("a workflow that does not exist: %v", err)
	}
}
