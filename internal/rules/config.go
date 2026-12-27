// Package rules decides which configured rule applies to an issue or
// pull request.
package rules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"
)

// Config is a parsed and validated config file.
type Config struct {
	// Templates is a directory of Markdown issue templates, relative to the repository root.
	// Empty means the platform's own directory.
	Templates string `yaml:"templates"`
	// IgnoreTemplates names files in Templates that people submit unchanged,
	// such as checklists.
	IgnoreTemplates []string `yaml:"ignore_templates"`
	// PullRequestTemplates is a file or directory. Empty means the places the
	// platform looks in.
	PullRequestTemplates string `yaml:"pull_request_templates"`
	// Bypass exempts issues and pull requests from every rule.
	Bypass bypass `yaml:"bypass"`
	Rules  []Rule `yaml:"rules"`
}

// A Rule applies when every condition it sets matches.
type Rule struct {
	Name string `yaml:"name"`
	// On is the kind the rule is about. Empty means Issue.
	On Kind `yaml:"on"`
	// Bypass exempts from this rule only, in addition to the one in Config.
	Bypass bypass     `yaml:"bypass"`
	When   conditions `yaml:"when"`

	Comment string   `yaml:"comment"`
	Labels  []string `yaml:"labels"`
	Close   string   `yaml:"close"`
	// Fail makes the check command fail, which can block a merge.
	Fail bool `yaml:"fail"`
}

func (r Rule) kind() Kind {
	if r.On == "" {
		return Issue
	}
	return r.On
}

type conditions struct {
	UnfilledTemplate bool   `yaml:"unfilled_template"`
	Title            *regex `yaml:"title"`
	Body             *regex `yaml:"body"`
	// The next two are one condition: it matches if any of them is incomplete.
	MissingSections []string `yaml:"missing_sections"`
	Unchecked       []string `yaml:"unchecked"`
}

func (c conditions) checksCompleteness() bool {
	return len(c.MissingSections) > 0 || len(c.Unchecked) > 0
}

func (c conditions) empty() bool {
	return !c.UnfilledTemplate && c.Title == nil && c.Body == nil && !c.checksCompleteness()
}

type regex struct{ *regexp.Regexp }

func (r *regex) UnmarshalYAML(node *yaml.Node) error {
	var pattern string
	if err := node.Decode(&pattern); err != nil {
		return err
	}
	if pattern == "" {
		return fmt.Errorf("line %d: empty pattern matches everything", node.Line)
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	r.Regexp = compiled
	return nil
}

var ruleName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Load reads a config file. Unknown keys are errors.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Kinds returns the kinds that have rules.
func (c Config) Kinds() []Kind {
	var kinds []Kind
	for _, r := range c.Rules {
		if !slices.Contains(kinds, r.kind()) {
			kinds = append(kinds, r.kind())
		}
	}
	return kinds
}

func (c Config) validate() error {
	if err := c.Bypass.validate(); err != nil {
		return err
	}
	if len(c.Rules) == 0 {
		return errors.New("no rules")
	}
	seen := map[string]bool{}
	for i, r := range c.Rules {
		// The name goes inside an HTML comment, so it cannot hold arbitrary text.
		if !ruleName.MatchString(r.Name) {
			return fmt.Errorf("rule %d: name %q must be lowercase words joined by hyphens", i+1, r.Name)
		}
		if seen[r.Name] {
			return fmt.Errorf("rule %q is defined twice", r.Name)
		}
		seen[r.Name] = true
		if r.When.empty() {
			return fmt.Errorf("rule %q has no conditions and would match everything", r.Name)
		}
		if r.Comment == "" && len(r.Labels) == 0 && r.Close == "" && !r.Fail {
			return fmt.Errorf("rule %q does nothing: set comment, labels, close or fail", r.Name)
		}
		if err := r.Bypass.validate(); err != nil {
			return fmt.Errorf("rule %q: %w", r.Name, err)
		}
		switch r.On {
		case "", Issue:
			if r.Fail {
				return fmt.Errorf("rule %q: fail needs on: pull_request", r.Name)
			}
		case PullRequest:
			if r.Close != "" {
				return fmt.Errorf("rule %q: close is only for issues, use fail for pull requests", r.Name)
			}
		default:
			return fmt.Errorf("rule %q: on must be issue or pull_request, got %q", r.Name, r.On)
		}
		if r.Close != "" && r.Close != "not_planned" && r.Close != "completed" {
			return fmt.Errorf("rule %q: close must be not_planned or completed, got %q", r.Name, r.Close)
		}
	}
	return nil
}
