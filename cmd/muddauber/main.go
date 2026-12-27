// Command muddauber applies rules from a config file to GitHub and GitLab
// issues and pull requests.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/Smiduweorc/muddauber/internal/rules"
)

const usage = `Usage:
  muddauber check [--apply] [--root DIR] [--config FILE] [--json]
  muddauber scan [--repo PATH] [--since AGE] [--apply] [--limit N]
                 [--platform NAME] [--root DIR] [--config FILE] [--json]
  muddauber --version

check looks at the issue or pull request that a GitHub Actions run is for, or
the merge request of a GitLab pipeline. It prints the rule that matches, and
exits with 3 if that rule says fail.
scan prints the matching rules for a repository's recent issues and pull
requests, open and closed. It does not exit with 3.
With --apply, both also comment, label and close as the rule says. scan --apply
only changes open ones, and skips those it has commented on before.

Options:
  --apply          carry out the matching rule (default: print it). Not for
                   check on GitLab, where scan --apply does this
  --repo PATH      owner/name on GitHub, group/name on GitLab
                   (default: the repository the CI job runs in)
  --since AGE      only what was created in this time, such as 90m or 24h.
                   Required by scan --apply. Longer than the time between runs,
                   so that a late or failed run misses nothing
  --limit N        how many issues, and how many pull requests, to scan, newest
                   first, 1 to 1000 (default 200). With --since, more than this
                   is an error
  --platform NAME  github or gitlab (default: gitlab in GitLab CI, else github)
  --root DIR       checkout that holds the config and templates (default ".")
  --config FILE    config file, relative to --root
                   (default ".github/muddauber.yml" or ".gitlab/muddauber.yml")
  --json           print one JSON object per match

Environment:
  GITHUB_TOKEN, GITLAB_TOKEN     needed by --apply and for private repositories
  GITHUB_API_URL, CI_API_V4_URL  API address of a self-hosted server. Set by CI
  check also reads the variables that GitHub Actions and GitLab CI set

Examples:
  muddauber scan --repo bridge-core/editor --root ./editor
  muddauber check
  muddauber scan --platform gitlab --apply --since 24h

Exit codes: 0 success, 1 a request or file failed, 2 bad arguments or config,
3 check matched a rule with fail
`

const (
	exitFailure = 1
	exitUsage   = 2
	exitRule    = 3
	scanMax     = 1000
)

// version is set by scripts/tasks.sh build and by GoReleaser.
var version = ""

// currentVersion falls back to what go install records about the module.
func currentVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "dev"
}

type usageError struct{ error }

// ruleError is a match of a rule with fail.
type ruleError struct{ error }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	err := dispatch(ctx, args, getenv, stdout)
	if err == nil {
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "muddauber:", err)
	if _, ok := errors.AsType[usageError](err); ok {
		_, _ = fmt.Fprintln(stderr, "Run 'muddauber --help' for usage.")
		return exitUsage
	}
	if _, ok := errors.AsType[ruleError](err); ok {
		if getenv("GITHUB_ACTIONS") == "true" {
			// Shows the reason on the pull request as well as in the log.
			_, _ = fmt.Fprintln(stderr, "::error::"+annotation.Replace(err.Error()))
		}
		return exitRule
	}
	return exitFailure
}

// annotation escapes text for a GitHub Actions workflow command.
var annotation = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")

type options struct {
	platform string
	root     string
	config   string
	json     bool
	apply    bool
	repo     string
	limit    int
	since    time.Duration
}

func dispatch(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := io.WriteString(stdout, usage)
		return err
	}
	if args[0] == "--version" {
		_, err := fmt.Fprintln(stdout, "muddauber", currentVersion())
		return err
	}
	command := args[0]
	if command != "check" && command != "scan" {
		return usageError{fmt.Errorf("unknown command %q", command)}
	}
	opts, err := parseOptions(command, args[1:], getenv)
	if errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return usageError{err}
	}
	if command == "check" && opts.apply && opts.platform == "gitlab" {
		return usageError{errors.New("check --apply is not for GitLab: it would need a write token in merge request pipelines. Use scan --apply in a scheduled pipeline")}
	}

	host := platforms[opts.platform]
	if opts.config == "" {
		opts.config = host.config
	}
	cfg, err := rules.Load(filepath.Join(opts.root, opts.config))
	if err != nil {
		return usageError{err}
	}
	templates, err := cfg.LoadTemplates(opts.root, host.issueTemplates, host.pullRequestTemplates)
	if err != nil {
		return usageError{err}
	}
	if command == "check" {
		return check(ctx, opts, cfg, templates, getenv, stdout)
	}
	return scan(ctx, opts, cfg, templates, getenv, stdout)
}

func parseOptions(command string, args []string, getenv func(string) string) (options, error) {
	opts := options{platform: "github"}
	if getenv("GITLAB_CI") != "" {
		opts.platform = "gitlab"
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.root, "root", ".", "")
	flags.StringVar(&opts.config, "config", "", "")
	flags.BoolVar(&opts.json, "json", false, "")
	flags.BoolVar(&opts.apply, "apply", false, "")
	if command == "scan" {
		flags.StringVar(&opts.platform, "platform", opts.platform, "")
		flags.StringVar(&opts.repo, "repo", "", "")
		flags.IntVar(&opts.limit, "limit", 200, "")
		flags.DurationVar(&opts.since, "since", 0, "")
	}
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if _, ok := platforms[opts.platform]; !ok {
		return options{}, fmt.Errorf("--platform must be github or gitlab, got %q", opts.platform)
	}
	if command == "check" {
		return opts, nil
	}
	if opts.limit < 1 || opts.limit > scanMax {
		return options{}, fmt.Errorf("--limit must be 1 to %d, got %d", scanMax, opts.limit)
	}
	if opts.since < 0 {
		return options{}, fmt.Errorf("--since must be positive, got %s", opts.since)
	}
	if opts.apply && opts.since == 0 {
		return options{}, errors.New("scan --apply needs --since, so that it leaves older issues alone")
	}
	return opts, nil
}

func check(ctx context.Context, opts options, cfg rules.Config, templates rules.Templates, getenv func(string) string, stdout io.Writer) error {
	i, err := currentItem(ctx, opts.platform, getenv)
	if err != nil {
		return err
	}
	matched := cfg.FirstMatch(templates, i)
	if matched == nil || !i.Open {
		return nil
	}
	if opts.apply && changes(matched.Rule) {
		t, err := platforms[opts.platform].open("", true, getenv)
		if err != nil {
			return err
		}
		// A restarted job finds its own comment and finishes the rest.
		commented, err := handled(ctx, t, i, matched.Rule)
		if err == nil {
			err = apply(ctx, t, i, matched.Rule, commented)
		}
		if err != nil {
			return applyError(i, matched.Rule, err)
		}
	}
	if err := report(stdout, opts.json, i, *matched); err != nil {
		return err
	}
	if !matched.Fail {
		return nil
	}
	reasons := append([]string{fmt.Sprintf("the description does not pass the rule %q", matched.Name)}, matched.Problems...)
	if matched.Comment != "" {
		reasons = append(reasons, strings.TrimSpace(matched.Comment))
	}
	return ruleError{errors.New(strings.Join(reasons, "\n"))}
}

func applyError(i rules.Item, r rules.Rule, err error) error {
	return fmt.Errorf("apply rule %q to %s %d: %w", r.Name, i.Kind, i.Number, err)
}

func scan(ctx context.Context, opts options, cfg rules.Config, templates rules.Templates, getenv func(string) string, stdout io.Writer) error {
	if opts.apply {
		if err := checkRepeatable(cfg); err != nil {
			return err
		}
	}
	t, err := platforms[opts.platform].open(opts.repo, opts.apply, getenv)
	if err != nil {
		return err
	}
	var cutoff time.Time
	if opts.since > 0 {
		cutoff = time.Now().Add(-opts.since)
	}
	var items []rules.Item
	for _, kind := range cfg.Kinds() {
		recent, err := recentItems(ctx, t, kind, opts.limit, cutoff, opts.apply)
		if err != nil {
			return fmt.Errorf("list %ss: %w", kind, err)
		}
		items = append(items, recent...)
	}
	var failures []error
	for _, i := range items {
		matched := cfg.FirstMatch(templates, i)
		if matched == nil {
			continue
		}
		if opts.apply {
			if !changes(matched.Rule) {
				continue
			}
			done, err := handled(ctx, t, i, matched.Rule)
			if err == nil && done {
				continue
			}
			if err == nil {
				err = apply(ctx, t, i, matched.Rule, false)
			}
			if err != nil {
				failures = append(failures, applyError(i, matched.Rule, err))
				continue
			}
		}
		if err := report(stdout, opts.json, i, *matched); err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}

func report(w io.Writer, asJSON bool, i rules.Item, m rules.Match) error {
	if asJSON {
		return json.NewEncoder(w).Encode(struct {
			Kind     rules.Kind `json:"kind"`
			Number   int        `json:"number"`
			Rule     string     `json:"rule"`
			Title    string     `json:"title"`
			Problems []string   `json:"problems,omitempty"`
		}{i.Kind, i.Number, m.Name, i.Title, m.Problems})
	}
	// Titles are written by strangers: %q keeps terminal escape codes out of the log.
	title := strings.Trim(fmt.Sprintf("%q", i.Title), `"`)
	_, err := fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", i.Kind, i.Number, m.Name, title)
	return err
}
