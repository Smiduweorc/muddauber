package rules

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Templates holds the text of the description templates for each kind.
type Templates map[Kind][]string

// GitLab runs these lines when a description is saved and removes them from it.
var quickAction = regexp.MustCompile(`(?m)^/[a-z_]+([ \t].*)?$`)

// LoadTemplates reads the templates that the rules need from the checkout in
// root. issueDir is used when the config does not name a directory, and
// pullRequestPaths, of which any may be absent, when it names no path.
func (c Config) LoadTemplates(root, issueDir string, pullRequestPaths []string) (Templates, error) {
	templates := Templates{}
	for _, kind := range []Kind{Issue, PullRequest} {
		unfilled, completeness := c.uses(kind)
		if !unfilled && !completeness {
			continue
		}
		paths, named := []string{issueDir}, c.Templates
		if kind == PullRequest {
			paths, named = pullRequestPaths, c.PullRequestTemplates
		}
		if named != "" {
			paths = []string{named}
		}
		found, err := readTemplates(root, paths, named != "")
		if err != nil {
			return nil, err
		}
		if kind == Issue {
			if err := ignore(found, c.IgnoreTemplates); err != nil {
				return nil, err
			}
		}
		if len(found) == 0 && unfilled {
			return nil, fmt.Errorf("no .md templates in %s, but a rule uses unfilled_template", strings.Join(paths, ", "))
		}
		for _, text := range found {
			templates[kind] = append(templates[kind], text)
		}
		if err := c.checkNames(kind, templates[kind]); err != nil {
			return nil, err
		}
	}
	return templates, nil
}

// uses reports whether rules of a kind compare with whole templates, and
// whether they look at sections or boxes.
func (c Config) uses(kind Kind) (unfilled, completeness bool) {
	for _, r := range c.Rules {
		if r.kind() == kind {
			unfilled = unfilled || r.When.UnfilledTemplate
			completeness = completeness || r.When.checksCompleteness()
		}
	}
	return unfilled, completeness
}

// readTemplates returns the text of each .md file by file name. A path is a
// file or a directory. Its last element is matched without regard to case, as
// GitHub does.
func readTemplates(root string, paths []string, required bool) (map[string]string, error) {
	found := map[string]string{}
	for _, path := range paths {
		parent := filepath.Join(root, filepath.Dir(path))
		siblings, err := os.ReadDir(parent)
		if err != nil && (required || !errors.Is(err, fs.ErrNotExist)) {
			return nil, fmt.Errorf("read templates: %w", err)
		}
		index := slices.IndexFunc(siblings, func(e os.DirEntry) bool { return strings.EqualFold(e.Name(), filepath.Base(path)) })
		if index < 0 {
			if required {
				return nil, fmt.Errorf("read templates: %s does not exist", path)
			}
			continue
		}
		files := []string{filepath.Join(parent, siblings[index].Name())}
		if siblings[index].IsDir() {
			if files, err = filepath.Glob(filepath.Join(files[0], "*.md")); err != nil {
				return nil, fmt.Errorf("read templates: %w", err)
			}
		}
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				return nil, fmt.Errorf("read template: %w", err)
			}
			found[filepath.Base(file)] = stripFrontMatter(string(raw))
		}
	}
	return found, nil
}

func ignore(found map[string]string, names []string) error {
	for _, name := range names {
		if _, ok := found[name]; !ok {
			return fmt.Errorf("ignore_templates: there is no issue template %q", name)
		}
		delete(found, name)
	}
	return nil
}

// checkNames rejects a section or box that no template has. A misspelled one
// would match every description.
func (c Config) checkNames(kind Kind, templates []string) error {
	if len(templates) == 0 {
		return nil
	}
	headings, boxes := map[string]bool{}, map[string]bool{}
	for _, template := range templates {
		for _, s := range sections(template) {
			headings[s.key] = true
		}
		for text := range tasks(template) {
			boxes[text] = true
		}
	}
	for _, r := range c.Rules {
		if r.kind() != kind {
			continue
		}
		for _, name := range r.When.MissingSections {
			if !headings[headingKey(name)] {
				return fmt.Errorf("rule %q: no template has a # heading %q", r.Name, name)
			}
		}
		for _, text := range r.When.Unchecked {
			if !boxes[strings.ToLower(normalize(text))] {
				return fmt.Errorf("rule %q: no template has a task list item %q", r.Name, text)
			}
		}
	}
	return nil
}

func stripFrontMatter(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	rest, found := strings.CutPrefix(text, "---\n")
	if !found {
		return text
	}
	_, body, found := strings.Cut(rest, "\n---\n")
	if !found {
		return text
	}
	return body
}
