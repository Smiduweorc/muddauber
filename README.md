# muddauber

![muddauber logo](./assets/logo.png)

> He looks so silly omg. I had a hard time drawing this one because they are so thin.

A command-line tool that applies rules from a config file to GitHub and GitLab issues
and pull requests. It can comment, label, close an issue, or fail a check until a
pull request description is complete. It is meant to run in CI.

> Think of this as a maintainer utility (I made this because I run several git hosting systems and I needed to cleanly manage them), it is probably not usable for most people.

## Install/Clone

With Go 1.27.5 or later:

```sh
go install github.com/Smiduweorc/muddauber/cmd/muddauber@latest
```

Each [release](https://github.com/Smiduweorc/muddauber/releases) has binaries for
Linux, macOS and Windows, and `.deb` and `.rpm` packages.

## Use

Put the rules in the repository they are for, in `.github/muddauber.yml` or
`.gitlab/muddauber.yml`. This one closes issues that are empty or still the
untouched template:

```yaml
rules:
  - name: unfilled-template
    when:
      unfilled_template: true
    comment: Please open a new issue with the template filled out.
    close: not_planned
```

Then list the past issues it matches, from a checkout of that repository. Nothing is
changed without `--apply`:

```sh
muddauber scan --repo OWNER/NAME
muddauber scan --platform gitlab --repo GROUP/NAME
```

[muddauber.example.yml](muddauber.example.yml) has more rules to copy.

### Issues

On GitHub, run `muddauber check --apply` in a workflow for `issues` events. Give the
job `issues: write` and set `GITHUB_TOKEN`.

GitLab does not start a pipeline for a new issue. Run this in a
[scheduled pipeline](https://docs.gitlab.com/ci/pipelines/schedules/):

```sh
muddauber scan --apply --since 24h
```

`--since` has to be longer than the time between runs. Items that already have the
rule's comment are skipped, and a reopened issue stays open. A rule that adds labels
or closes needs a `comment` for this.

Set `GITLAB_TOKEN` to a project access token with the `api` scope and the Planner
role, or Developer if a rule labels merge requests. The CI job token cannot comment.

### Pull requests

This rule fails the check until both sections are filled in and the box is ticked.
`pull_request` also means GitLab merge requests:

```yaml
rules:
  - name: incomplete-pr
    on: pull_request
    when:
      missing_sections: [Summary, Testing]
      unchecked: [I ran the tests]
    comment: Please fill in the Summary and Testing sections.
    fail: true
```

On GitHub, run it in a workflow of its own:

```yaml
on:
  pull_request:
    types: [opened, edited, reopened, synchronize, ready_for_review]
permissions:
  contents: read
jobs:
  description:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          # The rules of the target branch, so a pull request cannot change them.
          ref: ${{ github.event.pull_request.base.sha }}
      - run: curl -sSfL https://github.com/Smiduweorc/muddauber/releases/download/v0.1.0/muddauber_0.1.0_linux_amd64.tar.gz | sudo tar -xz -C /usr/local/bin muddauber
      - run: muddauber check
```

On GitLab, in `.gitlab-ci.yml`, with an image that has git, curl and tar:

```yaml
description:
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
  script:
    - curl -sSfL https://github.com/Smiduweorc/muddauber/releases/download/v0.1.0/muddauber_0.1.0_linux_amd64.tar.gz | tar -xz -C /usr/local/bin muddauber
    # The rules of the target branch, so a merge request cannot change them.
    - git fetch --depth 1 "$CI_SERVER_PROTOCOL://gitlab-ci-token:$CI_JOB_TOKEN@$CI_SERVER_HOST:$CI_SERVER_PORT/$CI_MERGE_REQUEST_PROJECT_PATH.git" "$CI_MERGE_REQUEST_TARGET_BRANCH_NAME"
    - git checkout --quiet FETCH_HEAD
    - muddauber check
```

To block the merge, make the check required in GitHub's branch rules, or turn on
"Pipelines must succeed" in GitLab. GitHub checks again when the description is
edited. On GitLab the author has to retry the job.

The check does not comment on the pull request. For comments and labels, run
`scan --apply` on a schedule. On GitHub that job needs `pull-requests: write`.

### Bypass

`bypass` at the top of the config applies to every rule. Inside a rule it applies to
that rule. An issue or pull request is exempt if any entry fits:

```yaml
bypass:
  bots: true  # Dependabot and other accounts marked as bots
  authors: [octocat, "project_*_bot_*"]
  labels: [skip-template]
  drafts: true
  title: '^v[0-9]'
```

- GitLab does not mark every bot. List the others in `authors`.
- `*` matches any text. `renovate*` also exempts a stranger called `renovate-fan`.
- Anyone can write a title that fits `title`.
- On GitHub, add `labeled` and `unlabeled` to the workflow's `types` if you use
  `labels`. On GitLab, retry the job after adding the label.

## Config

Only the first rule that matches is used. An unknown key is an error.

| Key | Value |
| --- | --- |
| `templates` | Directory of Markdown issue templates. Default `.github/ISSUE_TEMPLATE` or `.gitlab/issue_templates` |
| `ignore_templates` | File names in that directory that people submit unchanged, such as checklists |
| `pull_request_templates` | File or directory. Default: where GitHub looks, or `.gitlab/merge_request_templates` |
| `bypass` | See [Bypass](#bypass) |
| `name` | Lowercase words joined by hyphens, unique |
| `on` | `issue` (default) or `pull_request` |
| `when.unfilled_template` | `true` matches an empty body or an untouched template |
| `when.title`, `when.body` | [Go regular expression](https://pkg.go.dev/regexp/syntax) |
| `when.missing_sections` | Names of `#` headings. Case and heading level do not count |
| `when.unchecked` | Texts of task list items |
| `comment` | Markdown to post, once per issue or pull request |
| `labels` | List of labels to add |
| `close` | `not_planned` or `completed`. Issues only. GitLab closes without a reason |
| `fail` | `true` makes `check` exit with 3. Pull requests only |

A rule needs a condition and an action. If it has several conditions, all of them must
match. `missing_sections` and `unchecked` count as one, which matches when any section
or box in them is incomplete. Each name has to be in one of your templates.

## Limitations

- This is really easy to bypass and a malicious actor can just fill in gibberish and it won't be stopped.
- A pull request can edit the workflow that checks it. Look for that in the diff.
- `missing_sections` only finds headings that start with `#`.
- If `scan --apply` comments on an issue and then fails to close it, later runs skip
  it. The error names the issue.
- With only YAML issue forms, `unfilled_template` stops with `no .md templates in ...`.
- Not yet run on a GitHub pull request from a fork.

## Licence

[ISC](LICENSE)

## Lore

Mud daubers hunt spiders, paralyze them with a sting, and seal them inside mud nests. I felt that it was something that would make sense in that if a maintainer saw a poorly done issue or PR, it would seal it shut directly.
