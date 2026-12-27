package rules

import (
	"errors"
	"slices"
	"strings"
)

// bypass exempts an item that fits any one of its entries.
type bypass struct {
	// Authors are user names, in which * stands for any text.
	Authors []string `yaml:"authors"`
	Bots    bool     `yaml:"bots"`
	Drafts  bool     `yaml:"drafts"`
	Labels  []string `yaml:"labels"`
	Title   *regex   `yaml:"title"`
}

func (b bypass) validate() error {
	for _, name := range b.Authors {
		if strings.Trim(name, "* ") == "" {
			return errors.New("bypass: an author that is empty or only * would exempt everyone")
		}
	}
	if slices.Contains(b.Labels, "") {
		return errors.New("bypass: a label is empty")
	}
	return nil
}

func (b bypass) covers(i Item) bool {
	return b.Bots && i.Bot ||
		b.Drafts && i.Draft ||
		b.Title != nil && b.Title.MatchString(i.Title) ||
		slices.ContainsFunc(b.Authors, func(pattern string) bool { return wildcard(pattern, i.Author) }) ||
		slices.ContainsFunc(b.Labels, func(name string) bool {
			return slices.ContainsFunc(i.Labels, func(label string) bool { return strings.EqualFold(name, label) })
		})
}

// wildcard compares without regard to case. path.Match would read the brackets
// in dependabot[bot] as a set of characters.
func wildcard(pattern, name string) bool {
	parts := strings.Split(strings.ToLower(pattern), "*")
	name, found := strings.CutPrefix(strings.ToLower(name), parts[0])
	if len(parts) == 1 {
		return found && name == ""
	}
	for _, part := range parts[1 : len(parts)-1] {
		if found {
			_, name, found = strings.Cut(name, part)
		}
	}
	return found && strings.HasSuffix(name, parts[len(parts)-1])
}
