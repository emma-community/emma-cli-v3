# Changelog

All notable changes to the emma CLI v3. Versions follow
[Semantic Versioning](https://semver.org/); until the v3 rehearsal passes,
releases are pre-releases and any of them may change commands or output. The
exit codes may change before 1.0; each change is listed under Behaviour changes.

## Unreleased

- Service apps without a project of their own (granted several projects or
  the whole company) can keep their project in a context: `emma auth login
  --project UUID --project-group UUID` checks and saves both, `emma config set
  project UUID` switches, and `config get-contexts` has a PROJECT column.
  `EMMA_PROJECT_ID` wins over the context's `project`. For an app whose token
  names its project, `project` is ignored, and `--project` with another
  project fails the login. A login with `--project` warns on stderr when
  `EMMA_PROJECT_ID` would make later commands fail or act in another project.
  `whoami` shows an empty permission level for an app
  without a project.
- emma-go-sdk-v3 v0.4.0 → v0.7.0. Since v0.5.0, the SDK's first public
  release, building from source no longer needs `GOPRIVATE` or access to a
  private repository, and CI no longer reads the `EMMA_SDK_READ_TOKEN` secret.
  v0.7.0 brings the project read listed first under Behaviour changes.
- Requires an API that serves
  `GET /v2/companies/{company}/projects/{project}`: `emma auth login` fails
  against one that does not.

Behaviour changes:

- `emma auth login` always reads the project's group from
  `GET /v2/companies/{company}/projects/{project}`, even when
  `--project-group`, the saved context or `EMMA_PROJECT_GROUP_ID` names one.
  Before, a named group skipped the only API call made with the key, so a key
  the API refuses was saved. A failed read saves nothing. After a login, a
  warning on stderr says when `EMMA_PROJECT_GROUP_ID` is not the group read.
- `emma auth login --project-group` with another group than the project's
  exits 1 (USAGE) and saves nothing.
- `emma auth login` without `--project-group` drops the `project-group` the
  context had, including one set with `emma config set`.
- Every command that needs the project group and has no pinned one (no
  `project-group` in the context, no `EMMA_PROJECT_GROUP_ID`) now reads
  `GET /v2/companies/{company}/projects/{project}` instead of
  `GET /v1/projects`, and against an API without that route fails with exit 6
  (AUTH).
- A key granted several projects or the whole company, whose token names no
  project, now works with a project (`--project`, the context's `project` or
  `EMMA_PROJECT_ID`) and its group (`--project-group`, the context's
  `project-group` or `EMMA_PROJECT_GROUP_ID`) set; `emma auth login` checks
  the group against the API as for any key. Without them login and every
  command that needs the project exit 1 (USAGE) and name the missing setting;
  before, they always failed with exit 6 (AUTH) for such a key.
- An `EMMA_PROJECT_ID` that is not a UUID fails every command that calls the
  API with exit 1 (USAGE), also for a key whose token names its project.
  Before, the variable was not read.
- Every command: writing the final error to stderr waits at most 1 s, so a
  stderr that stopped reading (a paused terminal) no longer holds back the
  exit code at that write; the error is then lost. Other notes on stderr
  (except `emma microvm exec`'s warnings, see below) and documents on stdout
  are written as before.
- `emma product template`: placed, a `--set` `providerComputeType` now fills
  the `cpuType`, `cpuCount` and `ramSizeMb` that type fixes, unless `--set`
  gives them. Before, a SHARED-only type such as Hetzner's cx23 kept the
  default STANDARD `cpuType` and the plan could not be priced. An unknown
  type at the location exits 1 (USAGE).
- `emma product template`: a product that takes an SSH key now has a
  `customerKey` placeholder unless `--set` names `customerKey` or `sshKeyId`.
  The platform refuses a machine without one (`MISSING_PRODUCT_ATTRIBUTE`),
  which before showed up only at plan check.
- `emma product template`: every `subnetwork` line it creates now has an
  `addressSpace` placeholder. Plan check accepts a subnetwork without one,
  but Hetzner refuses it after the order is placed ("invalid subnetwork").
- Exit code 7 `COMMAND_FAILED` is new: `emma microvm exec` exits with it when
  the command it ran exited non-zero or by a signal.

Other changes:

- `emma microvm exec ID -- CMD [ARGS...]` runs a command in a microVM (the
  product `micro-vm`) and streams its output; `-o json`/`-o yaml` print
  `{instanceId, sandboxId, exitCode, stdout, stderr}`, with at most 16 MiB
  each of stdout and stderr (`"truncated": true` when the rest was dropped).
  It uses the normal emma login, with no separate microVM domain or API key
  (ones that a build from source saved in the config file are ignored).
  - It needs the OPERATE permission on the project. A service app with
    `FULL_ACCESS` and companies in some account states are refused.
  - A paused microVM is refused and not resumed: run `emma instance resume`
    first. A microVM that paused itself because its lifetime ran out may still
    be listed as running, and then `resume` is refused too.
  - A refusal before the command starts exits 2, or 6 for HTTP 401 and 403.
    No usable answer before the command was sent is 5 `NO_USABLE_ANSWER`;
    once it was sent, 5 `OUTCOME_UNKNOWN` (it may have run). When the
    microVM's agent reports that nothing was started, the exit is 5
    `NO_USABLE_ANSWER` without saying a retry is safe.
  - The platform cuts a command's connection after 1 hour: exit 5, and the
    command may still be running, whatever `--timeout` says.
  - While the command runs the CLI extends the microVM's lifetime
    (`timeoutSeconds`, 5 minutes when unset). A refused extension is a warning
    on stderr, or `warnings` in the `-o json`/`-o yaml` document, and never
    stops the command by itself; the CLI stops waiting once the microVM is
    gone or no longer running.
  - `--timeout D` terminates the command after D (SIGTERM, then SIGKILL 5 s
    later): exit 4 `TIMEOUT` with `details.killed` and the output so far.
    There is no default limit. Ctrl-C or SIGTERM terminates it the same way:
    exit 130 or 143 `INTERRUPTED`; a second one ends the CLI at once. The exit
    is 5 when the command's end is not seen, also when the platform refuses
    the signal (maximum run time reached, microVM being changed) or is too
    slow to deliver it. Child processes of the command may still run.
  - When the output cannot be written (a full disk), the CLI terminates the
    command and exits 5 `OUTCOME_UNKNOWN`. A stalled reader holds off neither
    `--timeout` nor Ctrl-C. A closed pipe (`| head`) ends the CLI by
    SIGPIPE, and the command runs on. Its warnings on stderr are each waited
    for at most 1 s.

- Homebrew on macOS: the cask clears the quarantine flag after install. With
  v0.1.0, Gatekeeper killed `emma` on first run ("Apple could not verify").
- `plan check`, `plan create` and `apply` send a number given for an
  attribute the catalogue types as a string as that text:
  `--set products[virtual-machine].attributes.customerKey=20940` is sent as
  `"20940"`; before, the catalogue refused it (`INVALID_PRODUCT_ATTRIBUTE_TYPE`)
  unless the value was quoted. `product template --set` writes it as text too.
  The CLI reads the definition of each product whose line holds a number.
- `product template --provider DO` and `--provider EMMA` work: the template
  fills connectorName with the connector the platform orders through
  (`digitalocean`, `cloudstack`), read from the project's orderable providers;
  before, it wrote the lower-cased code (`do`, `emma`) and the platform
  refused the template with HTTP 422 `ERR_CONFIGURATION_DRIFT`. If that read
  fails, the lower-cased code is used as before.
- A template states each link once. The platform may give one edge from both
  ends (DigitalOcean: each `sg-rule-*` line's edge to its security group, and
  the security group's dependent link to the rule); the file held both, and
  `plan check` refused it with HTTP 400 `ERR_VALIDATION` and no message.
- `instance list` shows AGE (`23h`, `3d`) instead of the full CREATED time and
  cuts NAME at 32 characters; `-o json` and `instance get` keep both whole.
- The `Open attributes` line of `plan check`, `plan create` and `apply` names
  each attribute once, required ones first, and counts the rest past about 60
  characters (`+17 more (-o json lists them)`); it left out no key before and
  ran to about 500 columns for a machine.
- Built with Go 1.27 (toolchain go1.27.5) and `emma-go-sdk-v3` v0.3.0; no
  change in behaviour.
- On `emma-go-sdk-v3` v0.4.0 (broker spec v0.2.5, catalog spec v0.10.0).
- From `emma-go-sdk-v3` v0.4.0: an error page in place of the JSON error a
  broker call declares (a 503 or 502 page labelled JSON, from the gateway or
  a proxy) now reports its HTTP status and a `bodyPreview` of the page under
  `-o json`, as every other unreadable error answer does. Before, it said
  only "undecodable api answer". The exit code is still 5
  (`NO_USABLE_ANSWER`).
- Plan files may name a configuration (a Kubernetes cluster's node group)
  in a line's `links`: `counterpartConfigurationId`, `counterpartProductKey`,
  `configuration` and `linkAttributes`, on the `FROM` side, as the broker
  takes them. `plan check`, `plan create` and `apply` send them as written
  (they passed through untyped before; a test now holds it). A price quote of a template's lines sends a configuration link under the
  line's `links`; every other link stays a parent.

## v0.1.0 (2026-12-07)

- Homebrew: `brew install emma-community/tap/emma`. Release tags (not
  pre-releases) push the cask to `emma-community/homebrew-tap`.
- The repository is public. The SDK stays private, so building from source
  still needs read access to it.

## v0.1.0-rc.4 (2026-12-04)

Behaviour changes:

- From `emma-go-sdk-v3` v0.2.1: when the answer to `emma preset create` is lost
  on a reused connection and Go's HTTP client sends the request again on its
  own, the create now exits 0 with the preset it made; before, it exited 2
  "already exists" for its own preset. If the preset found under the key may be
  someone else's, it exits 5 with the preset key instead.
- Also from `emma-go-sdk-v3` v0.2.1, after such a resend: `emma plan create`
  waits out its own `ERR_PLAN_IN_PROGRESS` instead of exiting 2, and an order
  that meets `ERR_TARGET_BUSY` exits 5 with the idempotency key (the first send
  may have placed it) instead of 2. A resent request answered 408, 425, 429,
  401 or 403 is sent once more with the same key.

## v0.1.0-rc.3 (2026-12-04)

Behaviour changes:

- An order that ends `partial_failure` still exits 3 with `ORDER_FAILED`, but its
  message now says that some products may be running and billed, so do not
  order again, and to check with `emma order get <id>` and `emma instance list`;
  `details.status` and `details.orderId` name the status and the order. A
  full failure reads as before.

## v0.1.0-rc.2 (2026-12-04)

Behaviour changes:

- From `emma-go-sdk-v3` v0.2.0: a plain `http://` API URL (`--api-url` or
  `EMMA_API_URL`) is a usage error (exit 1) unless the host is loopback, and
  so is a URL with a query, fragment or user info; redirects are refused, so
  a token or secret is never sent to another host; the SDK's client has
  default timeouts (10 s dial, 10 s TLS, 120 s response headers, 300 s per
  exchange); an answer the SDK cannot read after a write exits 5 with the
  idempotency key.
- Exit codes: Ctrl-C or SIGTERM before anything was written exits 130 or 143
  (`INTERRUPTED`, "nothing was ordered"); while waiting for a placed order it
  exits 4 with the order id; while a write may be in flight it exits 5 with the
  idempotency key. An order stuck in `accept_failed` for more than 3 minutes
  exits 4 (`ORDER_ACCEPT_STALLED`) instead of 3. An unreadable API answer, an
  HTML error page, 408, 425 and 429, and a token call that timed out exit 5
  (`NO_USABLE_ANSWER` when nothing was written) instead of 1 or 6. Errors
  carry `retryAfterSeconds` and a short `bodyPreview`.
- Recovery: an exit 5 from `plan order`, `apply`, `plan create` or
  `preset create` reports `planId`, `projectionToken`, `presetKey` and the
  recipe. `plan order` and `instance pause|resume|reboot|delete` accept
  `--idempotency-key`; with a key `plan order` sends one order and never
  re-asks about a changed plan.

- One scalar rule for `--set` and unquoted values in plan and preset files: a
  plain value is a number only if it reads back as the same text, so `007`,
  `1.10`, `0644`, `1e3` and `+5` stay strings; `true`/`false` are booleans
  and `null` is null. A file that is valid JSON is read as JSON.
- Plan and preset files: a second YAML document, a null or empty
  `ephemeralId` or `operationType`, and field names that differ only in case
  are refused (exit 1).
- A day-2 command (`instance pause` and the like) retries a failed instance
  read inside the settle window, and Ctrl-C while settling exits 4 with the
  order id and "do not order again".
- The default config directory is tightened to 0700 when it is wider; a
  directory chosen with `--config` only gets a warning when others can write
  it.
- `emma instance reboot --wait` with a failed order now exits 3
  (`ORDER_FAILED`, `details.state` the state read) even when the instance
  reads POWERED_ON, which a reboot starts from; pause and resume keep the
  reached-target warning.
- A table list that shows fewer rows than the total prints a hint on stderr.
- Internal: the unused `internal/poller` package is removed.

Additions:

- SIGTERM is handled like Ctrl-C (exit 4 while waiting).
- CI: tests on Linux, macOS and Windows, a 90% coverage gate, actionlint,
  govulncheck, pinned actions, Dependabot, and an SPDX SBOM per release
  archive; gosec is enabled.

- `emma product template` prints the whole topology of a product: after the
  product's line, a line for every product the platform says it needs (the
  members created with it and its closed prerequisite chain, from the
  platform's configuration and prerequisite resolutions), each with its
  `ephemeralId`, the `links[]` the platform states and the values it settled.
  A Hetzner machine's template is the machine, its volume, security group and
  rule, subnet, subnetwork and network. Prerequisites the platform finds in
  the project are linked by instance id. Needs MANAGE now.
- `emma product template --use KEY=INSTANCE_ID` links to a running instance
  instead of creating that line and the lines only it needed.
- `emma product template --set products[LINE].attributes.KEY=VALUE`: the
  product's own values go to the platform, which fills what it derives from
  them on the other lines.
- `--set` paths take `[KEY]` (the line of that productKey,
  `products[subnet].attributes.cidr`) and `[*]` (every line that has the
  rest of the path). A placeholder refusal names the `[KEY]` path.
- `emma provider accounts`: the provider account (`providerAccountId`) each
  orderable provider's connector orders with, or the candidates where there
  are several. Needs MANAGE.
- `emma product types KEY --provider P --location L`: the compute types sold
  at a location, with the CPU and RAM each implies, cheapest first.
- `emma product cheapest KEY`: the product and the members created with it
  priced at every place, cheapest first, one row per place (`--cpu`, `--ram`,
  `--cpu-type`, `--provider`, `--location`, `--limit`).
- `emma product template`: where the platform does not derive the product's
  provider account, the account lookup fills it, or the placeholder lists the
  candidates.
- `emma product cheapest --per-place N` (1–10, default 1): up to N machines
  per place, its cheapest then the other machines sold there, each its own
  row with the place repeated, every row ranked by price. `-o name` keeps
  `PROVIDER DATACENTRE TYPE` per row.
- On `emma-go-sdk-v3` v0.2.0 (broker spec v0.2.3, catalog spec v0.9.3).
  `go.mod` names `toolchain go1.26.11`, so a source build fetches that Go
  release unless `GOTOOLCHAIN=local`. The provider account lookup is the SDK's `Client.ProviderAccounts`: it now probes every
  orderable connector, also those that need no account (whose row still
  says `(none needed)`), and `product template`'s account fill reads the
  orderable providers first. The price request's candidates are the SDK's
  named type.

## v0.1.0-rc.1 (internal preview)

The first release candidate, for internal review only: a pre-release in the
private repository with archives for darwin, linux and windows (amd64,
arm64) and `checksums.txt`. Not published anywhere else; the binaries are not
signed or notarized. Dated by its tag.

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
- `emma order list|get|changes|wait`: the project's orders (`--stage`,
  `--source`, `--plan`, `--query`), an order's progress, what it did to each
  product instance, and waiting with exit codes 0, 3, 4 and 5.
- `emma instance list|get|operations`: product instances of every product
  (`--product KEY`, `--status`, `--tag`), a machine's operational state,
  operations with eligibility and reasons.
- `emma instance pause|resume|reboot|delete ID` with `--wait`/`--timeout`:
  inline day-2 orders; `delete` asks (`--yes` without a terminal) and exits 2
  when the instance is already gone. Under `--wait`, pause, resume and reboot
  also check the instance's state (OFS #349): a failed order whose instance
  reached the target state exits 0 with a warning; a completed order whose
  instance did not exits 3 with `INSTANCE_NOT_IN_TARGET_STATE`.
- `emma preset list|get|create -f FILE|delete`.
- A `--wait` that times out now names `emma order wait ID` and
  `emma order get ID` to follow the order.
- README: the complete v2 → v3 command mapping.
