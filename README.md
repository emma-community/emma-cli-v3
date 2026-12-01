# emma CLI v3

> **Experimental.** Commands, flags and output may change in any `v3.0.0-x`
> pre-release until the CLI v3 rehearsal passes. The exit codes below are a
> contract and do not change meaning.

`emma` is the command-line interface for the **emma new-architecture customer
API** (`/external/v2`), built on
[`emma-go-sdk-v3`](https://github.com/emma-community/emma-go-sdk-v3). The v2 CLI
([`emma-cli`](https://github.com/emma-community/emma-cli)) drives the legacy API
and stays separate; the two do not share a config file.

It covers login, contexts, `whoami`, the product catalogue, deployment plans
and `apply`. Orders, product instances and presets arrive next.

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
| `emma product list` | the products the platform offers (`--page`, `--size`) |
| `emma product get KEY` | a product and its attribute definitions |
| `emma product schema KEY` | the JSON Schema of a product's attributes (`-o json`) |
| `emma product shapes KEY` | valid attribute combinations, e.g. vCPU × RAM (`-a ATTR`, `--where KEY=VALUE`) |
| `emma product template KEY` | a starter plan file (`--provider`, `--location`, `--template`, `--name`) |
| `emma plan check -f FILE` | what the plan would be: price, limits, prerequisites, blockers; saves nothing |
| `emma plan create -f FILE` | save the plan; shows the same and the plan id |
| `emma plan get ID` / `plan list` | a saved plan / the project's plans |
| `emma plan delete ID` | delete a plan (asks; `--yes` without a terminal) |
| `emma plan order ID` | order a saved plan (asks; `--projection-token`, `--wait`, `--timeout`) |
| `emma apply -f FILE` | create the plan, show it, ask, order (`--yes`, `--wait`, `--timeout`, `--dry-run`) |

Commands that read a plan file take `-f FILE` (`-` for stdin) and `--set
PATH=VALUE` (repeatable). Global flags: `-o table|json|yaml|name` (default `table`), `--context NAME`,
`--yes`/`-y`, `--config PATH`.

## Creating things: plan, then order

Every create goes through a **deployment plan**: a saved, priced set of
product lines, ordered as a whole. Price, limit checks and prerequisites are
not commands of their own; they show in `plan check` and `plan create`.

```sh
emma product template network --name my-net > net.yaml   # a starter plan file
emma plan check -f net.yaml                                # the dry run: saves nothing
emma apply -f net.yaml --wait                              # save, show price, ask, order, wait
```

`apply` is `plan create`, a confirmation and `plan order`. If the saved plan
cannot be ordered, or you decline, `apply` deletes the plan it saved.

The order names the plan's **projection token**, so what is ordered is what
was shown. If the plan changed in between (an edit, a re-price), the broker
refuses with 409; the CLI shows the plan as it is now and asks again. With
`--yes`, or without a terminal, it never orders a changed plan: it exits 2,
and under `-o json` the error's `details.plan` is the new plan.

Writes return the order at once. `--wait` polls it until it completes (exit
0), fails (3) or `--timeout` (default `30m`) passes while it runs (4); it
behaves the same with or without a terminal. Exit 5 means the order may or
may not have been placed: check before ordering again.

### Plan files

YAML or JSON:

```yaml
name: my-net                  # the plan's name
description: optional
products:                     # one or more product lines
  - productKey: network
    operationType: CREATE     # default CREATE; also RESIZE, DELETE, CLONE
    attributes:               # KEY: VALUE, or the SDK's [{attributeKey, value}]
      name: my-net
```

A line without `ephemeralId` gets a fresh one. Every other line field
(`quantity`, `productInstanceId`, `links`, `answeredRelations`,
`linkOperations`, `operationAttributes`, `origin`) is the SDK's
`PlanProductWrite` field as it is. Unknown fields are an error.

### `product template`

Prints one CREATE line of the product with its mandatory attributes. Each
value comes from, in order:

1. **placement**: `--provider` and `--location` (a location code such as
   `eu-west-3`, or its id) fill `connectorName` (the provider code in lower
   case), `dataCenterName` (the location code) and `locationId`. A product
   with `templateId` also gets an OS template orderable there: `--template ID`,
   else the first one without a driver build (`driverProfile` `NONE`), else
   the first; it fills `templateId` and `driverProfile`. Without both flags
   nothing is placed; an unknown location lists the provider's codes.
2. the `name` attribute: `--name`, else `KEY-xxxxxx` (random); `--name` also
   names the plan.
3. the attribute's default.
4. a placeholder `<required: TYPE>`, which `plan check`, `plan create` and
   `apply` refuse to send until it is replaced.

The table output is commented YAML that lists the optional attributes; `-o
yaml` and `-o json` print the bare document.

### `--set PATH=VALUE`

Overrides one value of the plan file before it is sent; repeatable, applied
in order.

- `PATH` is map keys separated by `.`, each optionally followed by `[N]` list
  indexes, from 0: `name`, `products[0].attributes.cpuCount`,
  `products[0].attributes.tags[1]`. A missing key is created (a list when an
  index follows); `[N]` one past the end appends. Keys cannot contain `.`,
  `[` or `]`. Use the attribute map form of the file to set attributes by
  key.
- `VALUE` is one YAML value: `4` and `true` and `null` are typed, `[a, b]` is
  a list, `{k: v}` a map, anything else a string. Quote it to force a string:
  `--set 'products[0].attributes.name="007"'`. An empty value is `""`.

Quote the expression in zsh and other shells that expand `[…]`. A bad path
or value exits 1.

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
A plan that was saved but cannot be ordered exits 2 with code
`PLAN_NOT_EXECUTABLE` and its blockers in `details`.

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
| `emma provider list` | `emma product list`: v3 lists what can be ordered, not providers |
| `emma vm vm-configs`, `emma volume volume-configs` | `emma product shapes virtual-machine`, `emma product shapes data-volume` |
| `emma provider datacenter-list`, `location-list`, `os-list` | `emma product template KEY --provider P --location L [--template ID]` picks and checks them |
| `emma vm create --name … --vcpu …` | `emma product template virtual-machine … > vm.yaml`, then `emma apply -f vm.yaml --set …` |
| (no dry run) | `emma plan check -f FILE`, or `emma apply --dry-run` |
| `emma vm create` then `emma vm wait` | `emma apply -f FILE --wait` |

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
