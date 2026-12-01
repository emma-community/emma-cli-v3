# emma CLI v3

> **Experimental.** Commands, flags and output may change in any `v3.0.0-x`
> pre-release until the CLI v3 rehearsal passes. The exit codes below are a
> contract and do not change meaning.

`emma` is the command-line interface for the **emma new-architecture customer
API** (`/external/v2`), built on
[`emma-go-sdk-v3`](https://github.com/emma-community/emma-go-sdk-v3). The v2 CLI
([`emma-cli`](https://github.com/emma-community/emma-cli)) drives the legacy API
and stays separate; the two do not share a config file.

This is the scaffold: login, contexts, `whoami`, `version` and shell completion.
The resource nouns (products, plans, orders, instances, presets) arrive next.

## Install from source

The SDK is private while the CLI is experimental, so tell Go not to use the
public proxy for this organisation and let git authenticate to GitHub (for
example with `gh auth setup-git`):

```sh
go env -w GOPRIVATE='github.com/emma-community/*'
git clone https://github.com/emma-community/emma-cli-v3 && cd emma-cli-v3
make emma          # ./emma, with the version stamped in
```

Requires Go 1.26 or later.

## Log in

The CLI uses service-app credentials (client id and secret) and checks them
against the API before saving them:

```sh
emma auth login --contour dev --client-id my-app --context dev   # prompts for the secret
printf '%s\n' "$SECRET" | emma auth login --contour dev --client-id my-app --client-secret-stdin
emma whoami
```

`--contour` is `dev`, `staging` or `prod` (default `prod`); `--api-url` names
any other gateway (including `/external`). `--project-group` pins the project
group and skips its lookup.

## Config

The config file is `~/.emma/v3/config.yaml` (mode 0600, directory 0700),
apart from the v2 CLI's `~/.emma/config.yaml`. `--config` or `$EMMA_CONFIG`
selects another file. It holds named contexts and the current one:

```yaml
current-context: dev
contexts:
  - name: dev
    contour: dev
    client-id: my-app
    client-secret: …
    project-group: …   # optional
```

The client secret is stored in plain text in that file; a keychain store is
planned. Commands never print it (`config view` shows `REDACTED`).

**The environment wins over the file**, field by field, with the SDK's names:

| Variable                | Overrides                       |
|-------------------------|---------------------------------|
| `EMMA_CLIENT_ID`        | `client-id`                     |
| `EMMA_CLIENT_SECRET`    | `client-secret`                 |
| `EMMA_API_URL`          | `contour` / `api-url`           |
| `EMMA_PROJECT_GROUP_ID` | `project-group`                 |
| `EMMA_CONFIG`           | the config file path (`--config` wins) |

With both credential variables set, no config file is needed at all.

## Commands

| Command | What it does |
|---|---|
| `emma auth login` | check credentials, save them as a context, make it current |
| `emma auth logout` | remove a context and its secret (asks; `--yes` without a terminal) |
| `emma config view` | print the config, secrets redacted |
| `emma config get-contexts` | list contexts, `*` marks the current one |
| `emma config use-context NAME` | switch the current context |
| `emma config set KEY VALUE` | set `contour`, `api-url` or `project-group` of a context |
| `emma whoami` | company, project group, project and permission level |
| `emma version` | CLI, SDK and Go versions |
| `emma completion bash\|zsh\|fish\|powershell` | shell completion script |

Global flags: `-o table|json|yaml|name` (default `table`), `--context NAME`,
`--yes`/`-y`, `--config PATH`.

## Output

- `-o table`: for people; columns may change.
- `-o json`: for programs. API objects are the SDK's types verbatim. Lists are
  `{"items": [...], "page": 0, "size": 20, "total": 42}`.
- `-o yaml`: the JSON document as YAML (same keys).
- `-o name`: one id or name per line, to pipe into another command.

Results go to stdout; errors and notes go to stderr. Under `-o json` (and
`-o yaml`) an error is a document on stderr:

```json
{"error": "emma: GET /external/v1/projects: HTTP 403 FORBIDDEN: …", "status": 403, "code": "FORBIDDEN", "details": null}
```

`status` is the HTTP status (`null` without an API answer), `code` the API's
error code or the CLI's (`USAGE`, `AUTH`, `TIMEOUT`, `OUTCOME_UNKNOWN`,
`ORDER_FAILED`), `details` the API's details verbatim.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success; an order completed |
| 1 | usage or validation error, a prompt refused without a terminal, or a local failure (config file) |
| 2 | the API refused the request (4xx other than 401/403) |
| 3 | an order ended `failed`, `partial_failure` or `accept_failed` |
| 4 | timeout while an order (or resource) was still running; it may still finish |
| 5 | outcome unknown: an order may or may not have been placed, or the API gave no usable answer (5xx, network) |
| 6 | authentication or permission: no or wrong credentials, HTTP 401/403 |

The mapping from SDK errors lives in [`internal/exitcode`](internal/exitcode/exitcode.go).
Codes 3–5 come with the order commands.

## No prompts without a terminal

The CLI asks only when stdin is a terminal. Anything that would ask fails
instead, with exit 1 and the flag to pass: `--yes` for confirmations,
`--client-secret` or `--client-secret-stdin` for the secret.

## From v2

| v2 (`emma-cli`) | v3 |
|---|---|
| `~/.emma/config.yaml` | `~/.emma/v3/config.yaml` |
| `emma auth login --client-id --client-secret` | same, plus `--contour`, `--client-secret-stdin` |
| `emma auth whoami` | `emma whoami` |
| `-o table\|json\|yaml\|wide` | `-o table\|json\|yaml\|name` |
| `emma vm …`, `emma spot …`, `emma k8s …` | product instances, arriving with the nouns; no `vm` aliases |

## Development

```sh
make all          # build, vet, lint, test
make cover        # coverage of internal/... (main and the test fake excluded)
make live         # against dev, read-only, with ~/.emma/dev-sdk-cli.env
make tidy-check
```

`make live` reads the same env file as the SDK's live suite (`EMMA_API_BASE`,
`EMMA_CLIENT_ID`, `EMMA_CLIENT_SECRET`, `EMMA_COMPANY_GLOBAL_ID`,
`EMMA_PROJECT_GLOBAL_ID`) and skips without it.

### CI

CI fetches the private SDK, which the default `GITHUB_TOKEN` cannot read. The
repository needs the Actions secret **`EMMA_SDK_READ_TOKEN`**: a token (a
fine-grained PAT or a GitHub App token) with read access to the contents of
`emma-community/emma-go-sdk-v3`. Until it is added, CI fails at
`go mod tidy -diff`.

## License

MIT. Parts of `internal/` are adapted from the v2 CLI, also MIT.
