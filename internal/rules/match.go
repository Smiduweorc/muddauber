package rules

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Kind is what a rule is about.
type Kind string

// GitLab merge requests are PullRequest too.
const (
	Issue       Kind = "issue"
	PullRequest Kind = "pull_request"
)

// Item is an issue, pull request or merge request.
type Item struct {
	Kind Kind
	// Number is the one shown to people. GitLab calls it the IID.
	Number    int
	Title     string
	Body      string
	Author    string
	Bot       bool
	Draft     bool
	Labels    []string
	Open      bool
	CreatedAt time.Time
}

// normalize collapses whitespace: web editors change line endings and
// trailing spaces even when the author typed nothing.
func normalize(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// A Match is a rule that applies to an item.
type Match struct {
	Rule
	// Problems says which sections and boxes are incomplete, if the rule asks.
	Problems []string
}

// FirstMatch returns the first rule, in config order, that applies to the
// item, or nil.
func (c Config) FirstMatch(t Templates, i Item) *Match {
	if c.Bypass.covers(i) {
		return nil
	}
	for _, r := range c.Rules {
		if r.kind() != i.Kind || r.Bypass.covers(i) {
			continue
		}
		if problems, ok := r.When.match(t[i.Kind], i); ok {
			return &Match{r, problems}
		}
	}
	return nil
}

func (c conditions) match(templates []string, i Item) ([]string, bool) {
	if c.UnfilledTemplate && !unfilled(templates, i.Body) {
		return nil, false
	}
	if c.Title != nil && !c.Title.MatchString(i.Title) {
		return nil, false
	}
	if c.Body != nil && !c.Body.MatchString(i.Body) {
		return nil, false
	}
	if !c.checksCompleteness() {
		return nil, true
	}
	problems := c.problems(templates, i.Body)
	return problems, len(problems) > 0
}

func unfilled(templates []string, body string) bool {
	body = normalize(body)
	return body == "" || slices.ContainsFunc(templates, func(template string) bool {
		// GitLab saves a template without the quick actions in it.
		return body == normalize(template) || body == normalize(quickAction.ReplaceAllString(template, ""))
	})
}

func (c conditions) problems(templates []string, body string) []string {
	var untouched []section
	for _, template := range templates {
		untouched = append(untouched, sections(template)...)
	}
	written := sections(body)
	var problems []string
	for _, name := range c.MissingSections {
		key := headingKey(name)
		filled := slices.ContainsFunc(written, func(s section) bool {
			return s.key == key && s.content != "" && !slices.ContainsFunc(untouched, func(u section) bool {
				return u.key == key && u.content == s.content
			})
		})
		if !filled {
			problems = append(problems, fmt.Sprintf("section %q is missing or not filled in", name))
		}
	}
	boxes := tasks(body)
	for _, text := range c.Unchecked {
		if !boxes[strings.ToLower(normalize(text))] {
			problems = append(problems, fmt.Sprintf("box %q is not ticked", text))
		}
	}
	return problems
}
