package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/mtzatzos/orchestra/internal/domain"
)

var variable = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)

// Render fills in the variables of a title or a prompt. The values are not
// examined for variables. index and entry are for the items of a for_each step.
func Render(text string, t domain.Task, index int, entry domain.Entry) string {
	return variable.ReplaceAllStringFunc(text, func(m string) string {
		name := variable.FindStringSubmatch(m)[1]
		switch name {
		case "task.id":
			return strconv.FormatInt(t.ID, 10)
		case "task.title":
			return t.Title
		case "task.slug":
			return domain.Slug(t.Title)
		case "item.index":
			return strconv.Itoa(index)
		case "item.title":
			return entry.Title
		case "item.body":
			return entry.Body
		}
		if key, ok := strings.CutPrefix(name, "input."); ok {
			return t.Input[key]
		}
		return m
	})
}

var splits = []string{"markdown_sections", "checklist", "lines", "json"}

var (
	heading   = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	checkItem = regexp.MustCompile(`^[-*+] \[[ xX]\]\s+(.*)$`)
	fence     = regexp.MustCompile("^\\s*(```|~~~)")
)

// Split makes the entries of a for_each step from the text of its source file.
func Split(f domain.ForEach, text string) ([]domain.Entry, error) {
	out := []domain.Entry{}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	switch f.Split {
	case "json":
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			return nil, fmt.Errorf("the file is not a JSON array of {title, body}: %w", err)
		}
	case "lines":
		for line := range strings.Lines(text) {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, domain.Entry{Title: line})
			}
		}
	default:
		out = splitMarkdown(f, text)
	}
	for i := range out {
		out[i].Title, out[i].Body = strings.TrimSpace(out[i].Title), strings.Trim(out[i].Body, "\n")
		if out[i].Title == "" {
			return nil, fmt.Errorf("entry %d has no title", i+1)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the file has no entries")
	}
	return out, nil
}

func splitMarkdown(f domain.ForEach, text string) (out []domain.Entry) {
	open, fenced := false, false
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(line, "\n")
		if fence.MatchString(line) {
			fenced = !fenced
		} else if !fenced {
			h, c := heading.FindStringSubmatch(line), checkItem.FindStringSubmatch(line)
			switch {
			case f.Split == "markdown_sections" && h != nil && len(h[1]) <= f.Level:
				if open = len(h[1]) == f.Level; open {
					out = append(out, domain.Entry{Title: h[2]})
				}
				continue
			case f.Split == "checklist" && c != nil:
				open = true
				out = append(out, domain.Entry{Title: c[1]})
				continue
			case f.Split == "checklist" && line != "" && line[0] != ' ' && line[0] != '\t':
				open = false // only the indented lines belong to an entry
			}
		}
		if open {
			out[len(out)-1].Body += line + "\n"
		}
	}
	return out
}
