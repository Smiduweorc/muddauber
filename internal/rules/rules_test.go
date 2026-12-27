package rules

import (
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

const pullRequestTemplate = `## Summary
<!-- What does this change? -->

## Testing
Say how you tested it.

### Checklist
- [ ] I ran the tests
- [ ] I read CONTRIBUTING.md
`

func TestProblems(t *testing.T) {
	const (
		summary   = `section "Summary" is missing or not filled in`
		howTested = `section "Testing" is missing or not filled in`
		box       = `box "I ran the tests" is not ticked`
	)
	tests := []struct {
		name, body string
		want       []string
	}{
		{"complete", "## Summary\nFixes it\n## Testing\nBy hand\n- [x] I ran the tests\n", nil},
		{"complete with CRLF", "## Summary\r\nFixes it\r\n## Testing\r\nBy hand\r\n- [X] I ran the tests\r\n", nil},
		{"empty", "", []string{summary, howTested, box}},
		{"untouched", pullRequestTemplate, []string{summary, howTested, box}},
		{"headings deleted", "Fixes it. Tested by hand. - [x] I ran the tests", []string{summary, howTested, box}},
		{"only a comment written", "## Summary\n<!-- a\nb -->\n## Testing\nBy hand\n- [x] I ran the tests", []string{summary}},
		{"comment never closed", "## Summary\n<!-- Fixes it\n## Testing\nBy hand\n- [x] I ran the tests", []string{summary, howTested, box}},
		{"comment beside text", "## Summary <!-- short -->\n<!-- a --> Fixes it\n## Testing\nBy hand\n- [x] I ran the tests", nil},
		{"comment marker in code", "## Summary\n```html\n<!-- open\n```\n## Testing\nBy hand\n- [x] I ran the tests", nil},
		{"heading and box in code", "```\n## Summary\nFixes it\n- [x] I ran the tests\n```\n## Testing\nBy hand", []string{summary, box}},
		{"longer fence", "````\n```\n## Summary\nx\n````\n## Testing\nBy hand\n- [x] I ran the tests", []string{summary}},
		{"text only in a subsection", "## Summary\n### Why\nIt broke\n## Testing\nBy hand\n* [x] i ran the  tests", nil},
		{"only empty subsections", "## Summary\n### Why\n### How\n## Testing\nBy hand\n1. [x] I ran the tests", []string{summary}},
		{"other level, case and colon", "# summary:\nFixes it\n### TESTING ###\nBy hand\n- [x] I ran the tests", nil},
		{"empty form field", "### Summary\n\n_No response_\n\n### Testing\n\nBy hand\n- [x] I ran the tests", []string{summary}},
		{"second copy filled in", "## Summary\n\n## Summary\nFixes it\n## Testing\nBy hand\n- [x] I ran the tests", nil},
		{"text before the next section", "## Summary\n## Testing\nBy hand\n- [x] I ran the tests", []string{summary}},
		{"box not ticked", "## Summary\nFixes it\n## Testing\nBy hand\n- [ ] I ran the tests", []string{box}},
	}
	when := conditions{MissingSections: []string{"Summary", "Testing"}, Unchecked: []string{"I ran the tests"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := when.problems([]string{pullRequestTemplate}, tt.body); !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBypass(t *testing.T) {
	tests := []struct {
		name, yaml string
		item       Item
		want       bool
	}{
		{"nothing set", "{}", Item{Author: "dependabot[bot]", Bot: true, Draft: true, Labels: []string{"a"}}, false},
		{"bot", "{bots: true}", Item{Bot: true}, true},
		{"person", "{bots: true}", Item{Author: "robot"}, false},
		{"draft", "{drafts: true}", Item{Draft: true}, true},
		{"ready", "{drafts: true}", Item{}, false},
		{"author", "{authors: ['dependabot[bot]']}", Item{Author: "Dependabot[bot]"}, true},
		{"brackets are plain text", "{authors: ['dependabot[bot]']}", Item{Author: "dependabotb"}, false},
		{"longer name", "{authors: [renovate]}", Item{Author: "renovate-fan"}, false},
		{"wildcard", "{authors: ['project_*_bot_*']}", Item{Author: "project_1_bot_ab12"}, true},
		{"wildcard, middle missing", "{authors: ['project_*_bot_*']}", Item{Author: "project_1_ab12"}, false},
		{"wildcard, wrong end", "{authors: ['*[bot]']}", Item{Author: "x[bot]y"}, false},
		{"wildcard, no overlap", "{authors: ['ab*ba']}", Item{Author: "aba"}, false},
		{"label", "{labels: [skip-template]}", Item{Labels: []string{"bug", "Skip-Template"}}, true},
		{"other label", "{labels: [skip-template]}", Item{Labels: []string{"bug"}}, false},
		{"title", "{title: '^v[0-9]'}", Item{Title: "v2.7.52"}, true},
		{"other title", "{title: '^v[0-9]'}", Item{Title: "fix v2"}, false},
		{"any one entry", "{bots: true, labels: [x]}", Item{Labels: []string{"x"}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b bypass
			if err := yaml.Unmarshal([]byte(tt.yaml), &b); err != nil {
				t.Fatal(err)
			}
			if got := b.covers(tt.item); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFirstMatchBypass(t *testing.T) {
	config := Config{
		Bypass: bypass{Bots: true},
		Rules: []Rule{
			{Name: "issue", When: conditions{UnfilledTemplate: true}},
			{Name: "template", On: PullRequest, When: conditions{UnfilledTemplate: true}, Bypass: bypass{Drafts: true}},
			{Name: "empty", On: PullRequest, When: conditions{UnfilledTemplate: true}},
		},
	}
	tests := []struct {
		name, want string
		item       Item
	}{
		{"issue", "issue", Item{Kind: Issue}},
		{"pull request", "template", Item{Kind: PullRequest}},
		{"one rule bypassed", "empty", Item{Kind: PullRequest, Draft: true}},
		{"all rules bypassed", "", Item{Kind: PullRequest, Bot: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if match := config.FirstMatch(nil, tt.item); match != nil {
				got = match.Name
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func FuzzProblems(f *testing.F) {
	f.Add(pullRequestTemplate)
	f.Add("## Summary\n<!--\n```\n-->")
	when := conditions{MissingSections: []string{"Summary"}}
	f.Fuzz(func(t *testing.T, body string) {
		// Text above the first heading never changes what the sections hold.
		plain := when.problems(nil, body)
		if got := when.problems(nil, "intro\n\n"+body); !slices.Equal(got, plain) {
			t.Errorf("got %q, want %q", got, plain)
		}
	})
}
