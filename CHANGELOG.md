# Changelog

All notable changes to the emma CLI v3. Versions follow
[Semantic Versioning](https://semver.org/); until the v3 rehearsal passes,
releases are pre-releases and any of them may change commands or output. The
exit codes are a contract from the first release.

## Unreleased

Scaffold on `emma-go-sdk-v3` v0.1.0.

- `emma auth login` / `logout` with service-app credentials, checked against
  the API before they are saved; the secret from a flag, stdin, the
  environment or a terminal prompt.
- Config file `~/.emma/v3/config.yaml` (0600) with named contexts;
  `EMMA_CLIENT_ID`, `EMMA_CLIENT_SECRET`, `EMMA_API_URL`,
  `EMMA_PROJECT_GROUP_ID` win over it. `emma config view`, `get-contexts`,
  `use-context`, `set`.
- `emma whoami`: company, project group, project, permission level.
- `emma version` (CLI and SDK), `emma completion bash|zsh|fish|powershell`.
- Global `-o table|json|yaml|name`, `--context`, `--yes`, `--config`.
- Exit codes 0–6 and the JSON error document on stderr.
- No prompts without a terminal.
- `emma product list|get|schema|shapes|template`: the catalogue, attribute
  JSON Schema, valid attribute combinations and starter plan files with
  placement from `--provider`/`--location`/`--template`.
- `emma plan check|create|get|list|delete|order` and `emma apply -f`: plan
  files (YAML/JSON) with `--set PATH=VALUE` overrides; price, limit breaches,
  prerequisites and blockers in the plan output; ordering by projection token
  with a re-confirmation on 409 that `--yes` never skips; `--wait` and
  `--timeout` with exit codes 0, 3, 4 and 5; `apply --dry-run`.
- JSON output no longer HTML-escapes `<`, `>` and `&`.
