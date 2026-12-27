package rules

import (
	"regexp"
	"strings"
)

var (
	fence    = regexp.MustCompile("^ {0,3}(```+|~~~+)")
	heading  = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)[ \t]*#*[ \t]*$`)
	taskItem = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])[ \t]+\[([ xX])\][ \t]+(.*)$`)
)

type line struct {
	text string
	code bool
}

// visibleLines splits Markdown into the lines a reader sees: without HTML
// comments, and with the contents of code blocks marked.
func visibleLines(text string) []line {
	var lines []line
	var closing string
	inComment := false
	for raw := range strings.Lines(strings.ReplaceAll(text, "\r\n", "\n")) {
		raw = strings.TrimSuffix(raw, "\n")
		if closing != "" {
			lines = append(lines, line{raw, true})
			if trimmed := strings.TrimSpace(raw); strings.HasPrefix(trimmed, closing) && strings.Trim(trimmed, closing[:1]) == "" {
				closing = ""
			}
			continue
		}
		var visible string
		visible, inComment = cutComments(raw, inComment)
		if match := fence.FindStringSubmatch(visible); match != nil {
			closing = match[1]
			lines = append(lines, line{visible, true})
			continue
		}
		lines = append(lines, line{visible, false})
	}
	return lines
}

// cutComments removes HTML comments from one line. inComment is whether the
// line starts inside one, and the result whether it ends inside one.
func cutComments(text string, inComment bool) (string, bool) {
	var visible strings.Builder
	for {
		if inComment {
			_, after, found := strings.Cut(text, "-->")
			if !found {
				return visible.String(), true
			}
			text = after
		}
		before, after, found := strings.Cut(text, "<!--")
		visible.WriteString(before)
		if !found {
			return visible.String(), false
		}
		text, inComment = after, true
	}
}

type section struct {
	level   int
	key     string
	content string
}

// sections returns every # heading with the text below it, up to the next
// heading of the same or a higher level. Headings are not part of the text, so
// a section with only empty subsections is empty.
func sections(text string) []section {
	var found []section
	for _, l := range visibleLines(text) {
		if match := heading.FindStringSubmatch(l.text); match != nil && !l.code {
			found = append(found, section{level: len(match[1]), key: headingKey(match[2])})
			continue
		}
		below := 7
		for i := len(found) - 1; i >= 0; i-- {
			if found[i].level < below {
				found[i].content += l.text + "\n"
				below = found[i].level
			}
		}
	}
	for i := range found {
		found[i].content = normalize(quickAction.ReplaceAllString(found[i].content, ""))
		// GitHub writes this for a form field that was left empty.
		if found[i].content == "_No response_" {
			found[i].content = ""
		}
	}
	return found
}

func headingKey(text string) string {
	return strings.ToLower(strings.TrimSuffix(normalize(text), ":"))
}

// tasks returns the text of every task list item and whether it is ticked.
func tasks(text string) map[string]bool {
	found := map[string]bool{}
	for _, l := range visibleLines(text) {
		if match := taskItem.FindStringSubmatch(l.text); match != nil && !l.code {
			key := strings.ToLower(normalize(match[2]))
			found[key] = found[key] || match[1] != " "
		}
	}
	return found
}
