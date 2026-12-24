# emma CLI v3

> **Experimental.** Commands, flags and output may change in any `v0.x`
> pre-release until the CLI v3 rehearsal passes. The exit codes below are a
> contract and do not change meaning.

`emma` is the command-line interface for the **emma new-architecture customer
API** (`/external/v2`), built on
[`emma-go-sdk-v3`](https://github.com/emma-community/emma-go-sdk-v3). The v2 CLI
([`emma-cli`](https://github.com/emma-community/emma-cli)) drives the legacy API
and stays separate; the two do not share a config file.

It covers login, contexts, `whoami`, the product catalogue, deployment plans,
`apply`, orders, product instances with their day-2 operations, and presets.

## Install

With [Homebrew](https://brew.sh/) (macOS and Linux):

```sh
brew install emma-community/tap/emma
emma version
```

The tap is [`emma-community/homebrew-tap`](https://github.com/emma-community/homebrew-tap);
it holds the cask `emma`, updated on every release. Upgrade with
`brew upgrade emma`.

Without Homebrew, every [GitHub release](https://github.com/emma-community/emma-cli-v3/releases)
holds one archive per platform and `checksums.txt`. Releases with a
pre-release suffix such as `v0.1.0-rc.1` are GitHub pre-releases and never
reach Homebrew.

```sh
VERSION=v0.1.0
PATTERN='emma_*_darwin_arm64.tar.gz'   # see the table below
gh release download "$VERSION" --repo emma-community/emma-cli-v3 \
  --pattern "$PATTERN" --pattern checksums.txt
shasum -a 256 -c --ignore-missing checksums.txt   # Linux: sha256sum -c --ignore-missing
tar xzf emma_*.tar.gz emma
sudo install -m 0755 emma /usr/local/bin/emma     # or any directory on PATH
emma version
```

| Platform | `--pattern` |
| --- | --- |
| macOS, Apple silicon | `emma_*_darwin_arm64.tar.gz` |
| macOS, Intel | `emma_*_darwin_amd64.tar.gz` |
| Linux, x86-64 | `emma_*_linux_amd64.tar.gz` |
| Linux, ARM64 | `emma_*_linux_arm64.tar.gz` |
| Windows, x86-64 | `emma_*_windows_amd64.zip` |
| Windows, ARM64 | `emma_*_windows_arm64.zip` |

On Windows, unzip the archive and put `emma.exe` in a directory on `PATH`;
check the archive with
`Get-FileHash -Algorithm SHA256 emma_*.zip` against `checksums.txt`.

The binaries are **not signed or notarized**. The Homebrew cask clears the
quarantine flag after install. If macOS refuses to run a downloaded `emma`
("Apple could not verify…"), remove the flag yourself:

```sh
xattr -d com.apple.quarantine "$(command -v emma)"
```

Then log in and check the identity (see [Log in](#log-in)):

```sh
emma auth login --contour dev --client-id my-app
emma whoami
```

## Install from source

The CLI is built on the
[`emma-go-sdk-v3`](https://github.com/emma-community/emma-go-sdk-v3) module,
which Go fetches like any public module.

```sh
git clone https://github.com/emma-community/emma-cli-v3 && cd emma-cli-v3
make emma          # ./emma, with the version stamped in
```

Requires Go 1.27 or later.

## Log in

The CLI uses service-app credentials (client id and secret) and checks them
against the API before saving them:

```sh
emma auth login --contour dev --client-id my-app --context dev   # prompts for the secret
printf '%s\n' "$SECRET" | emma auth login --contour dev --client-id my-app --client-secret-stdin
emma whoami
```

`--contour` is `dev`, `staging` or `prod` (default `prod`); `--api-url` names
any other gateway (including `/external`).

Login always reads the project's group from the API, even when
`--project-group`, the saved context or `EMMA_PROJECT_GROUP_ID` names one, so a
key that may not read its project is not saved. `--project-group` saves the
group with the context, and later commands use it without reading it; login
fails when it is not the project's group. A login without the flag drops the
group the context had, and the environment's value is never saved. A failed
login leaves the config file unchanged. A login warns on stderr when
`EMMA_PROJECT_GROUP_ID` is not the group it read, or when `EMMA_PROJECT_ID`
would make later commands fail or act in another project than the `--project`
it checked.

A service app granted several projects, or the whole company, has no project
of its own: name the project it acts in with `--project` and that project's
group with `--project-group`, or with `EMMA_PROJECT_ID` and
`EMMA_PROJECT_GROUP_ID`. Login checks both against the API and saves what the
flags name; like the group, a project the context had does not outlive a login
without the flag. Use one context per project, or `emma config set project UUID`
to switch (and `emma config set project-group UUID` when the project is in
another group). Its permission level is per project, so `whoami` shows none.
For an app with a project of its own, `--project` with another project fails
the login, and a `project` in the context or the environment is ignored.

## Config

The config file is `~/.emma/v3/config.yaml` (mode 0600, directory 0700: an existing wide default directory is tightened;
a directory you chose with `--config` is never changed, and a warning on
stderr says when others can write it), apart from the v2 CLI's `~/.emma/config.yaml`. `--config` or `$EMMA_CONFIG`
selects another file. It holds named contexts and the current one:

```yaml
current-context: dev
contexts:
  - name: dev
    contour: dev
    client-id: my-app
    client-secret: …
    project-group: …   # optional; commands use it instead of reading the group
    project: …         # for an app without a project of its own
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
| `EMMA_PROJECT_ID`       | `project`; needs the project's group too, and is ignored for a key whose token names its project. A value that is not a UUID fails every command that calls the API |
| `EMMA_CONFIG`           | the config file path (`--config` wins) |

With both credential variables set, no config file is needed at all.
`emma auth login` differs: its flags win over the credential variables, it does
not read `EMMA_API_URL` (the URL comes from `--api-url`, `--contour` or the
context), and it reads the group from the API instead of using
`EMMA_PROJECT_GROUP_ID` (without `--project-group`, a value that is not a UUID
still fails it). In the same way `--project` wins over `EMMA_PROJECT_ID`, whose
value then causes a warning at most.

## Commands

| Command | What it does |
|---|---|
| `emma auth login` | check credentials, save them as a context, make it current |
| `emma auth logout` | remove a context and its secret (asks; `--yes` without a terminal) |
| `emma config view` | print the config, secrets redacted |
| `emma config get-contexts` | list contexts, `*` marks the current one |
| `emma config use-context NAME` | switch the current context |
| `emma config set KEY VALUE` | set `contour`, `api-url`, `project-group` or `project` of a context |
| `emma whoami` | company, project group, project and permission level |
| `emma version` | CLI, SDK and Go versions |
| `emma completion bash\|zsh\|fish\|powershell` | shell completion script |
| `emma product list` | the products the platform offers (`--page`, `--size`) |
| `emma product get KEY` | a product and its attribute definitions |
| `emma product schema KEY` | the JSON Schema of a product's attributes (`-o json`) |
| `emma product shapes KEY` | valid attribute combinations, e.g. vCPU × RAM (`-a ATTR`, `--where KEY=VALUE`) |
| `emma product types KEY --provider P --location L` | the compute types sold at a location with the CPU and RAM each implies, cheapest first |
| `emma product cheapest KEY` | the cheapest places to order a product at: provider, data centre, compute type, monthly price (`--cpu`, `--ram`, `--cpu-type`, `--provider`, `--location`, `--limit`, `--per-place`) |
| `emma provider accounts` | the provider account each orderable provider's connector orders with (`providerAccountId`) |
| `emma product template KEY` | a starter plan file: the product and every line the platform says it needs, linked (`--provider`, `--location`, `--template`, `--name`, `--set`, `--use`) |
| `emma plan check -f FILE` | what the plan would be: price, limits, prerequisites, blockers; saves nothing |
| `emma plan create -f FILE` | save the plan; shows the same and the plan id |
| `emma plan get ID` / `plan list` | a saved plan / the project's plans |
| `emma plan delete ID` | delete a plan (asks; `--yes` without a terminal) |
| `emma plan order ID` | order a saved plan (asks; `--projection-token`, `--wait`, `--timeout`) |
| `emma apply -f FILE` | create the plan, show it, ask, order (`--yes`, `--wait`, `--timeout`, `--dry-run`) |
| `emma order list` | the project's orders, newest first (`--stage`, `--source`, `--plan`, `--query`, `--page`, `--size`) |
| `emma order get ID` | an order's status, stage, failure reason, steps and resources |
| `emma order changes ID` | what an order did to each product instance (created, status before/after, changed fields) |
| `emma order wait ID` | wait until an order completes or fails (`--timeout`, default `30m`) |
| `emma instance list` | product instances of every product (`--product KEY`, `--status`, `--tag`, `--page`, `--size`) |
| `emma instance get ID` | one instance: product, name, record status, a machine's state, attributes |
| `emma instance operations ID` | the operations it offers, each eligible or not and why |
| `emma instance pause\|resume\|reboot ID` | a day-2 order (`--wait`, `--timeout`); under `--wait` also checks the instance's state |
| `emma instance delete ID` | order its deletion (asks; `--yes` without a terminal; `--wait`, `--timeout`) |
| `emma preset list` | presets (`--type`, `--status`, `--key`, `--page`, `--size`) |
| `emma preset get ID` | a preset and its definition |
| `emma preset create -f FILE` | save a preset from a YAML or JSON file |
| `emma preset delete ID` | delete a preset (asks; `--yes` without a terminal) |
| `emma microvm exec ID -- CMD [ARGS...]` | run a command in a microVM and print its output; exits 7 when the command exits non-zero |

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

## Orders, instances and day-2 operations

Everything an order made is a **product instance**, whatever the product:
`emma instance list --product virtual-machine` lists machines, `--product
network` networks. `STATUS` is the inventory record's status (`ACTIVE`,
`BUSY`, `DEGRADED`, `DELETING`, …); `STATE` is a machine's operational state
(`POWERED_ON`, `POWERED_OFF`, …), which only machines carry.

`instance pause`, `resume`, `reboot` and `delete` each place an inline order
and return it at once (`-o json`: `{action, order}`). Check `emma instance
operations ID` first: an operation the instance offers as not eligible is
refused (exit 2), and `WRONG_PRODUCT_STATE` names the state it needs.
`delete` asks first; if the instance does not exist, nothing is ordered and it
exits 2.

With `--wait` the command polls the order like `emma order wait` and prints
`{action, order, progress}`. Order fulfilment can report an operation that
worked as `failed` (OFS #349), so `pause`, `resume` and `reboot` then also read
the instance and give it up to a minute to reach the state the operation aims
at, adding `instance`, `instanceState` `{state, target, reached}` and, when the
two disagree, `warning`:

| Operation | Target state |
|---|---|
| `pause` | `POWERED_OFF`, `SUSPENDED` (machine) or `PAUSED` (record) |
| `resume`, `reboot` | `POWERED_ON` (machine), or `ACTIVE` for an instance without a machine state |

| Order | Instance | Exit |
|---|---|---|
| completed | in the target state | 0 |
| failed | in the target state | 0, with a warning on stderr and in `warning`; for `reboot` 3 (`ORDER_FAILED`, `details.state`), since the machine was already in the target state |
| failed | not in it | 3, `ORDER_FAILED` |
| completed | not in it | 3, `INSTANCE_NOT_IN_TARGET_STATE` (`details`: order status, state, target) |
| either | could not be read | the order's own outcome, with a warning |

A `--wait` that times out exits 4 and names the order: follow it with `emma
order wait ID` (or read it with `emma order get ID`); never order again.

### MicroVMs

A microVM is ordered as the product with key `micro-vm` (`emma apply`) and
deleted with `emma instance delete`, like any instance. `emma microvm exec`
runs a command in one, with your normal emma login:

```sh
emma microvm exec "$id" -- uname -a
emma microvm exec "$id" -o json -- sh -c 'ls / | wc -l'   # {instanceId, sandboxId, exitCode, stdout, stderr[, truncated][, warnings]}
emma microvm exec "$id" --timeout 10m -- make test       # SIGTERM after 10 minutes
```

It needs the OPERATE permission on the project; READ is not enough. The
platform also refuses a service app with `FULL_ACCESS`, and companies in
some account states. The instance must carry the `sandboxId` attribute (set
when its order completes); any other instance exits 2 `NOT_A_MICROVM`.

The command runs as given, without a shell, and stdin is not passed. Output
streams as it comes (`-o json` prints it at the end, at most 16 MiB of stdout
and 16 MiB of stderr; past that the rest is dropped and the document says
`"truncated": true`). The command's own non-zero exit is exit 7
`COMMAND_FAILED` with `details.exitCode`.

**A paused microVM is not resumed**: `exec` refuses it (exit 2) and runs
nothing. Resume it with `emma instance resume ID --wait`. A microVM that
paused itself because its lifetime ran out may still be listed as running,
and then `resume` is refused too.

When `exec` fails:

- The platform refuses the run before the command starts (the microVM is not
  running or is deleted, has reached its maximum run time, is being changed):
  nothing was started, exit 2, or 6 for HTTP 401 and 403. The message is the
  platform's, sometimes with a hint.
- Before it sends the command the CLI asks the platform to admit the run. A
  408, 425, 429, 5xx or no answer there exits 5 `NO_USABLE_ANSWER` (or the
  `code` of the platform's error body, when it has one): nothing was started,
  so retrying is safe.
- A 408, 425, 429 or 5xx answer to the command itself, a 400, 404, 409 or 422
  that does not show the platform refused it before passing it on (a bare
  "Not Found", say), a connection that broke after the command was sent, or
  output that broke off, exits 5 `OUTCOME_UNKNOWN`: the command may have run,
  or may still be running. A command that could not be sent at all (no
  connection) is `NO_USABLE_ANSWER`.
- When the microVM's agent itself answers Unavailable or DeadlineExceeded
  before it sent anything, the exit is 5 `NO_USABLE_ANSWER`, but the message
  says only that nothing was reported as started and does not say a retry is
  safe: verify before re-running a command that is not idempotent.

**Long commands.** While the command runs the CLI extends the microVM's
lifetime (its `timeoutSeconds`, 5 minutes when unset, at most 1 hour at a
time) every half lifetime, so a long command is not paused under it; a failed
extension is tried again an eighth of the lifetime later, about 2 s at least and never more than 15 s
later, while the last one granted lasts. A refused extension does not stop the
command: the CLI warns once per cause ("Warning: ..." on stderr; under
`-o json`/`-o yaml` in the document's `warnings`, or in `details.warnings`
of the error document when the run fails). The microVM may then pause, which
breaks the stream: exit 5 `OUTCOME_UNKNOWN`, and the message says so. The CLI
also stops waiting, with exit 5, when two extensions in a row answer that the
microVM does not exist (404), or when the last granted lifetime has run out
and two in a row are refused because the microVM does not exist or is not
running (404, 422).

**The platform cuts a command's connection after 1 hour.** The CLI then exits
5 `OUTCOME_UNKNOWN` and the command may still be running. A `--timeout` longer
than 1 hour is accepted, but does not lift this limit.

**Ending a command.** `--timeout D` ends the command after D: SIGTERM, then
SIGKILL 5 s later; exit 4 `TIMEOUT` with `details.killed` true and the output
it wrote. The timeout plus the kill's reserve (the 5 s grace, the 2 s confirm
and the 3 s start slack: 10 s) must fit the agent's ten-digit deadline
(9999999999 ms), or the command exits 1 before anything is sent. Ctrl-C or
SIGTERM to the CLI terminates the command the same way: exit 130 or 143
`INTERRUPTED` with `details.killed`. A second Ctrl-C or SIGTERM while the
command is being terminated ends the CLI at once: no document, no
`details.killed`, and the command may still be running. A command that catches
SIGTERM and exits by itself keeps its own exit code when the signal was answered
with an error or the connection broke before the answer. A command that had
already ended when SIGTERM was sent (the signal finds no process) keeps its own
result. Only the command is signalled: child processes it started may still run. The exit is 5, and the
command may still be running, when the CLI does not see it end: the platform
refuses the signal (the microVM has reached its maximum run time or is being
changed), is too slow to deliver it (about 2 s), or the command does not end
within 2 s of SIGKILL.

When the CLI cannot write the command's output (a full disk, say) it
terminates the command the same way and exits 5 `OUTCOME_UNKNOWN` with the
write error: the command may still be running or may have ended; a write that
fails while the command is already being terminated (`--timeout`, Ctrl-C)
keeps that exit and warns that the output is cut short. A write that fails on
the final `-o json` or `-o yaml` document keeps a confirmed outcome (exit 4,
130, 143 or 7, with its details) and adds the write error to the error
message; a command that succeeded exits 1 with the write error. A stalled
output reader (a pager nobody scrolls), or a stalled stderr that the warnings
go to, does not hold off `--timeout`, Ctrl-C or the lifetime extensions;
output that arrives while the command is being terminated and the reader is
still busy, or a last write the reader has not taken when the command ends, is
cut short with one warning. Its warnings on stderr are each waited for at most
1 s, as the final error is (see below): no warning or error of the CLI's own
holds back the exit code. A closed pipe (`| head`) ends the CLI by SIGPIPE as
for any program, and then no signal is sent: the command in the microVM runs
on.

### Presets

`emma preset create -f FILE` takes the SDK's preset request as YAML or JSON
(unknown fields are an error). Without `scopeLevel` and `scopeId` the preset is
placed in your project; a product line without `ephemeralId` gets one. Each
line pins its catalogue version: `productId` and `nodeVersionIds` come from
`emma product get KEY -o json`.

```yaml
presetKey: my-network
presetType: ORDER_TEMPLATE
name: My network
definition:
  products:
    - productKey: network
      scopeType: project
      productId: …
      nodeVersionIds: [ … ]
```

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

Prints a CREATE line of the product with its mandatory attributes and, after
it, a line for every product the platform says it needs to be ordered. Needs
MANAGE; saves nothing.

The platform decides the other lines; the CLI knows no product:

- the products **created with it**, from its configuration resolution: a
  virtual machine's system volume;
- its **prerequisites**, closed, from its prerequisite resolution: a
  machine's security group and subnet, the subnet's subnetwork, the
  subnetwork's network, and the rule the group is created with. The platform
  looks in the project first: a prerequisite it finds there is linked by
  instance id (`counterpartProductInstanceId`), not created, and the head
  comment lists it under "Reused".

Each line gets the platform's `ephemeralId` and the `links[]` it states
(`side` and `counterpartEphemeralId`, on the line that hangs off the other),
and the values the platform settled for it (connector, provider account and
data centre carried over from the product, values it derived). A network
needs nothing: its file is one line, as before.

Each remaining value comes from, in order:

1. **placement**: `--provider` and `--location` (a location code such as
   `eu-west-3`, or its id) fill `connectorName` (the provider code in lower
   case), `dataCenterName` (the location code) and `locationId`. A product
   with `templateId` also gets an OS template orderable there: `--template ID`,
   else the first one without a driver build (`driverProfile` `NONE`), else
   the first; it fills `templateId` and `driverProfile`. Without both flags
   nothing is placed; an unknown location lists the provider's codes.
2. the `name` attribute: `--name`, else `KEY-xxxxxx` (random); `--name` also
   names the plan. The other lines are named `NAME-THEIRKEY`.
3. the attribute's default.
4. a placeholder `<required: TYPE>`, which `plan check`, `plan create` and
   `apply` refuse to send until it is replaced, naming the `--set` path.
   Values no one publishes a default for stay placeholders: a subnet's `cidr`
   (for example `10.20.0.0/24`) is yours to choose.

`--set products[LINE].attributes.KEY=VALUE` (repeatable; `LINE` an index, a
productKey or `*`, as below) sets a value in the file. The product's own
values are set **before** the platform is asked and sent to it, so what it
derives from them is filled on the other lines: a Hetzner machine's
`providerComputeType` decides its volume's `sizeGb` and `providerDiskType`.
The rest are set once the lines are there.

`--use KEY=INSTANCE_ID` (repeatable) links to a running instance of product
`KEY` instead of the line the platform added: the lines that linked to that
line link to the instance, and the lines only it needed (the chain above it,
the members created with it) are left out. `--use subnet=ID` leaves out the
subnet, its subnetwork and its network. A product created with another (a
machine's volume) cannot be reused. Where the platform already reuses an
instance of `KEY`, `--use` replaces it.

The table output is commented YAML: its head lists each line, what it is for
(created with, or needed by, which line) and its open values, the reused
instances and the product's optional attributes; each link names the line it
points at. `-o yaml` and `-o json` print the bare document.

```sh
emma product template virtual-machine --provider HETZNER --location hel1 --name web \
  --set 'products[virtual-machine].attributes.providerAccountId=ACCOUNT_ID' \
  --set 'products[virtual-machine].attributes.providerComputeType=cx23' \
  --set 'products[virtual-machine].attributes.cpuType=SHARED' \
  --set 'products[virtual-machine].attributes.cpuCount=2' \
  --set 'products[virtual-machine].attributes.ramSizeMb=4096' > vm.yaml
emma plan check -f vm.yaml --set 'products[subnet].attributes.cidr=10.20.0.0/24'
```

### Lookups: accounts, compute types, the cheapest place

A machine's plan line needs a `providerAccountId` and a
`providerComputeType`. Three read-only commands find them; each needs
MANAGE (an app below it exits 6) and saves nothing.

- `emma provider accounts` lists, per provider and connector your project
  orders through, the provider account an order there uses. There is no
  account read on the gateway yet: the SDK's `Client.ProviderAccounts` asks
  the platform to resolve one machine line per connector and reads back the
  account it derives. Where the
  project group has several accounts for a connector, the row lists them
  (`one of …`) and a plan line must name one. `-o name` prints the ids.
- `emma product types virtual-machine --provider HETZNER --location hel1`
  lists the compute types sold there with the CPU type, count and RAM each
  implies, cheapest first as the platform ranks them (no price). It is
  `emma product shapes KEY -a providerComputeType -a cpuType -a cpuCount -a
  ramSizeMb --where providerCode=P --where dataCenterName=L`.
- `emma product cheapest virtual-machine` prices the product with the members
  the platform creates with it (the system volume, from the same resolution
  `product template` uses) at every place, and lists the places cheapest
  first: provider, data centre, the compute type chosen there, its CPU and
  RAM, the monthly price. `--cpu` and `--ram` are lower bounds (default 1 and
  1024 MB); `--cpu-type` picks one CPU type, else each is priced and a place
  shows its cheapest; `--provider` and `--location` keep those places;
  `--limit` (default 10, 0 for all). Each place shows its cheapest machine;
  `--per-place N` (1–10) lists up to N there, the cheapest then the other
  machines sold at that place, each its own row with the place repeated and
  every row ranked by price (so a place's rows need not be adjacent; a place
  may list fewer). Prerequisites (the network chain) are not priced. `-o
  name` prints `PROVIDER DATACENTRE TYPE`.

`product template` fills `providerAccountId` itself where the platform derives
it (one account for the connector). Where it does not, the template runs the
same account lookup: one account fills the value, several are listed in the
placeholder (`<required: string, one of A|B>`).

```sh
read -r p l t <<< "$(emma product cheapest virtual-machine --limit 1 -o name)"
emma product template virtual-machine --provider "$p" --location "$l" --name web \
  --set "products[virtual-machine].attributes.providerComputeType=$t" > vm.yaml
emma plan check -f vm.yaml --set 'products[subnet].attributes.cidr=10.20.0.0/24'
```

### `--set PATH=VALUE`

Overrides one value of the plan file before it is sent; repeatable, applied
in order.

- `PATH` is map keys separated by `.`, each optionally followed by list
  selectors in brackets: `[N]` an index from 0
  (`products[0].attributes.cpuCount`, `products[0].attributes.tags[1]`);
  `[KEY]` the one element whose `productKey` is `KEY`
  (`products[subnet].attributes.cidr`; none or several is an error); `[*]`
  every element where the rest of the path already exists
  (`products[*].attributes.providerAccountId`: fills the lines that have the
  attribute, adds it to none). A missing key is created (a list when an index
  follows); `[N]` one past the end appends. Keys cannot contain `.`, `[` or
  `]`. Use the attribute map form of the file to set attributes by key.
- `VALUE` is one YAML value. A plain value is a number only when it reads
  back as the same text (`4`, `1.5`; not `007`, `1e3`, `0x10`, `+5`), `true`
  and `false` are booleans, `null` is null, anything else is a string (so
  `1.10` and `0644` stay as typed). `[a, b]` is a list, `{k: v}` a map. The
  same rule reads unquoted values in plan and preset files. Quote it to force a string:
  `--set 'products[0].attributes.name="007"'`. An empty value is `""`.

Quote the expression in zsh and other shells that expand `[…]`. A bad path
or value exits 1.

## Output

- `-o table`: for people; columns may change.
- `-o json`: for programs. API objects are the SDK's types verbatim. Lists are
  `{"items": [...], "page": 0, "size": 20, "total": 42}`.
- `-o yaml`: the JSON document as YAML (same keys).
- `-o name`: one id or name per line, to pipe into another command.

Results go to stdout; errors and notes go to stderr. For every command,
writing the final error to stderr waits at most 1 s: a stderr nobody reads
loses it, and it does not hold back the exit code. Other notes on stderr before
it are written as before (except `emma microvm exec`'s warnings, also waited
for at most 1 s, see that command), and documents on stdout in full. Under `-o json` (and `-o yaml`) an error is a document on stderr:

```json
{"error": "emma: GET /external/v2/companies/…/projects/…: HTTP 403 FORBIDDEN: …", "status": 403, "code": "FORBIDDEN", "details": null}
```

`status` is the HTTP status (`null` without an API answer), `code` the API's
error code or the CLI's (`USAGE`, `AUTH`, `TIMEOUT`, `OUTCOME_UNKNOWN`,
`ORDER_FAILED`, `COMMAND_FAILED`), `details` the API's details verbatim. An order that ends `partial_failure` exits 3 like a failed one (`details.status` tells them apart, `details.orderId` names it), and its message says that some products may be running and billed, so do not order again.

## Exit codes

| Code | Name | Meaning |
|---|---|---|
| 0 | OK | success; an order completed |
| 1 | USAGE | usage or validation error, a prompt refused without a terminal, or a local failure (config file) |
| 2 | API_REFUSAL | the API refused the request (4xx other than 401/403 and a 404 of the project read) |
| 3 | ORDER_FAILED | an order ended `failed` or `partial_failure`, or a day-2 order completed but the instance is not in its target state |
| 4 | TIMEOUT | an order was placed and is not finished: timeout, Ctrl-C / SIGTERM while waiting, or `accept_failed` for more than 3 minutes (`ORDER_ACCEPT_STALLED`); it may still finish, so do not order again. `emma microvm exec --timeout`: the command ran past it and was terminated (`details.killed`, `details.status`) |
| 5 | OUTCOME_UNKNOWN | outcome unknown: an order may or may not have been placed (the error carries the idempotency key; replay with `--idempotency-key`), or the API gave no usable answer (5xx, 429, network, an unreadable body; `NO_USABLE_ANSWER` when nothing was written: retrying is safe; `emma microvm exec` also exits `NO_USABLE_ANSWER` when the microVM agent says nothing was started, which is not a claim that a retry is safe: see "Run a command in a microVM" in AGENTS.md); a failed `plan delete` or `preset delete` is `OUTCOME_UNKNOWN` with the id: check with `plan get` or `preset get`, and delete again (404 when it is done) |
| 6 | AUTH | authentication or permission: no or wrong credentials, HTTP 401/403; or the project read answered 404 or gave no usable project group |
| 7 | COMMAND_FAILED | `emma microvm exec`: the command ran and exited non-zero or by a signal (`details.exitCode`, `details.status`) |
| 130 | INTERRUPTED | Ctrl-C (SIGINT) before anything was written: nothing was ordered (`INTERRUPTED`); `emma microvm exec`: the command was terminated in the microVM (`details.killed`); a second Ctrl-C or SIGTERM while it is being terminated ends the CLI at once, with no document and no `details.killed`: the command may still run |
| 143 | INTERRUPTED | SIGTERM before anything was written: nothing was ordered (`INTERRUPTED`); `emma microvm exec`: the command was terminated in the microVM (`details.killed`); a second Ctrl-C or SIGTERM while it is being terminated ends the CLI at once, with no document and no `details.killed`: the command may still run |

The mapping from SDK errors lives in [`internal/exitcode`](internal/exitcode/exitcode.go).
A plan that was saved but cannot be ordered exits 2 with code
`PLAN_NOT_EXECUTABLE` and its blockers in `details`.

Plan and preset files must be one YAML document, with field names in the SDK's
exact case. `ephemeralId` and `operationType` may be absent, not null or empty.
A table list that shows fewer rows than exist prints `Showing N of M` on
stderr: use `--page` and `--size`.

## No prompts without a terminal

The CLI asks only when stdin is a terminal. Anything that would ask fails
instead, with exit 1 and the flag to pass: `--yes` for confirmations,
`--client-secret` or `--client-secret-stdin` for the secret.

## From v2

v2 named a command per resource kind; v3 has one set of commands for every
product (`instance …`, by product key) and creates and changes everything
through a deployment plan. There are no `vm` or `spot` aliases. Of v2's 66
commands, 43 have a v3 command, 16 are done through a plan file (`plan
check`/`apply`), and 7 have no v3 equivalent yet (marked **none**:
`provider accelerator-list`, `sg instance-list` and the five `sshkey`
commands). Of the `vm`/`spot actions`, `rename` and `transfer` have none
either, nor does `--watch`.

| v2 (`emma-cli`) | v3 |
|---|---|
| `~/.emma/config.yaml` | `~/.emma/v3/config.yaml` |
| `-o table\|json\|yaml\|wide` | `-o table\|json\|yaml\|name` |
| `emma auth login --client-id --client-secret` | `emma auth login`, plus `--contour`, `--client-secret-stdin` |
| `emma auth logout` | `emma auth logout` |
| `emma auth whoami` | `emma whoami` |
| `emma config set-context NAME` | `emma auth login --context NAME` (checks the credentials), `emma config set` |
| `emma config get-contexts` | `emma config get-contexts` |
| `emma config use-context NAME` | `emma config use-context NAME` |
| `emma config delete-context NAME` | `emma auth logout --context NAME` |
| `emma config vm-configs` | `emma product shapes virtual-machine` |
| `emma config spot-configs` | `emma product shapes virtual-machine --where spot=true` |
| `emma config k8s-configs` | `emma product shapes kubernetes-node-group` |
| `emma config volume-configs` | `emma product shapes data-volume` |
| `emma provider list` | `emma product list`: v3 lists what can be ordered, not providers; `emma provider accounts` lists the provider accounts |
| `emma provider location-list`, `datacenter-list`, `os-list` | `emma product template KEY --provider P --location L [--template ID]` picks and checks them |
| `emma provider accelerator-list` | **none** |
| `emma vm list` | `emma instance list --product virtual-machine` |
| `emma vm get --id` | `emma instance get ID` |
| `emma vm create --name … --vcpu …` | `emma product template virtual-machine … > vm.yaml`, then `emma apply -f vm.yaml --set …` |
| `emma vm delete --id` | `emma instance delete ID` |
| `emma vm actions --action start` | `emma instance resume ID` |
| `emma vm actions --action shutdown` | `emma instance pause ID` |
| `emma vm actions --action reboot` | `emma instance reboot ID` |
| `emma vm actions --action clone` | a plan line with `operationType: CLONE` and `productInstanceId` |
| `emma vm actions --action rename` | **none** (the SDK's `Instances().Patch` renames; no CLI command yet) |
| `emma vm actions --action transfer` | **none** |
| `emma vm wait --state` | `--wait` on the command that ordered, or `emma order wait ID` |
| `emma vm list --watch` | **none** |
| `emma spot list` | `emma instance list --product virtual-machine` (a spot machine has `spot: true`) |
| `emma spot get`, `delete` | `emma instance get ID`, `emma instance delete ID` |
| `emma spot create` | `emma apply -f vm.yaml --set 'products[0].attributes.spot=true'` |
| `emma spot actions` | `emma instance pause\|resume\|reboot ID` |
| `emma spot wait` | `--wait`, or `emma order wait ID` |
| `emma k8s list`, `get` | `emma instance list --product kubernetes-cluster`, `emma instance get ID` |
| `emma k8s create` | `emma product template kubernetes-cluster`, then `emma apply -f FILE` |
| `emma k8s edit` | a plan line with `productInstanceId` and the changed attributes (node groups are `kubernetes-node-group` instances) |
| `emma k8s delete` | `emma instance delete ID` |
| `emma volume list`, `get` | `emma instance list --product data-volume`, `emma instance get ID` |
| `emma volume create` | `emma product template data-volume`, then `emma apply -f FILE` |
| `emma volume delete` | `emma instance delete ID` |
| `emma volume attach`, `detach` | a plan line with `links` / `linkOperations` to the machine |
| `emma sg list`, `get` | `emma instance list --product security-group`, `emma instance get ID` |
| `emma sg create`, `update` | a plan of `security-group` and `sg-rule-*` lines (`emma product template security-group`) |
| `emma sg delete` | `emma instance delete ID` |
| `emma sg instance-add` | a plan line linking the machine to the security group (`links`) |
| `emma sg instance-list` | **none** (an instance's links are in `emma instance operations ID -o json`) |
| `emma sshkey list`, `get`, `create`, `update`, `delete` | **none**: SSH keys are not a product; a machine names its key in `customerKey` |
| `emma subnet list`, `get` | `emma instance list --product subnet`, `emma instance get ID` |
| `emma subnet create`, `edit` | a plan of a `subnet` line (`emma product template subnet`); an edit names `productInstanceId` |
| `emma subnet delete` | `emma instance delete ID` |
| `emma mcn list` | `emma instance list --product connection` (and `connectivity-center`, `vpc-peering`) |
| `emma mcn enable-network`, `disable-network`, `cloud-connect`, `cross-connect` | a plan of `connection`, `connectivity-center` or `vpc-peering` lines |
| `emma workflow list` | `emma preset list --type WORKFLOW` |
| `emma workflow create` | `emma preset create -f FILE` with `presetType: WORKFLOW` |
| `emma workflow delete` | `emma preset delete ID` |
| `emma completion`, `emma version` | the same |
| (no dry run) | `emma plan check -f FILE`, or `emma apply --dry-run` |
| (no order history) | `emma order list`, `emma order get ID`, `emma order changes ID` |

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

### Releases

`.goreleaser.yaml` builds `emma` for darwin, linux and windows on amd64 and
arm64 and packs each with `LICENSE`, `README.md` and `CHANGELOG.md`.

```sh
make release-check   # goreleaser check
make snapshot        # every target into dist/, nothing published
```

Pushing a tag `v*` runs `.github/workflows/release.yml`: vet and tests, then
GoReleaser attaches the archives and `checksums.txt` to a GitHub release in
this repository and pushes the cask `Casks/emma.rb` to
[`emma-community/homebrew-tap`](https://github.com/emma-community/homebrew-tap).
A tag with a pre-release suffix (`v0.1.0-rc.1`) becomes a pre-release, is
never marked latest and is not pushed to the tap. No container image or other
package is published.

The push to the tap needs the Actions secret **`HOMEBREW_TAP_TOKEN`**: a
fine-grained token with Contents read/write on `emma-community/homebrew-tap`
only. Without it, a release tag fails at the cask step after the GitHub
release is made.

## License

MIT. Parts of `internal/` are adapted from the v2 CLI, also MIT.
