# Driving emma from an agent

Rules for scripts and AI agents that run the `emma` CLI.

## Always

- Pass `-o json`. Parse stdout as JSON; table output changes without notice.
- Branch on the exit code, not on message text:

  | Code | Do |
  |---|---|
  | 0 | done |
  | 1 | fix the command line (the message names the flag); do not retry as is |
  | 2 | the API refused: read `code` and `details` from stderr, change the request |
  | 3 | the order failed (`code` `ORDER_FAILED`: read `details.statusReason`), or a day-2 order completed but the instance is not in its target state (`INSTANCE_NOT_IN_TARGET_STATE`: read `details.state`); nothing to retry blindly |
  | 4 | still running (also after Ctrl-C or SIGTERM while waiting): `emma order wait ID` again, or `emma order get ID` later; do not re-order |
  | 5 | outcome unknown: check (orders list, `details.idempotencyKey`) before acting again |
  | 6 | credentials or permission: stop and tell the user; retrying will not help |

- On failure, stderr under `-o json` is one document:
  `{"error": "...", "status": 403|null, "code": "FORBIDDEN", "details": {...}|null}`.
- Lists are `{"items": [...], "page", "size", "total"}`; use `-o name` for ids
  only, one per line.

## Never prompts

Without a terminal on stdin the CLI never asks. Whatever would ask exits 1
and names the flag:

- confirmations (`apply`, `plan order`, `plan delete`, `instance delete`,
  `preset delete`, `auth logout`) → `--yes`
- the client secret → `--client-secret-stdin` (pipe it) or `--client-secret`

## Credentials

Prefer the environment over writing a config file:

```sh
export EMMA_CLIENT_ID=… EMMA_CLIENT_SECRET=… EMMA_API_URL=https://api.dev.emma.ms/external
emma whoami -o json
```

The environment wins over the config file field by field. Use a throwaway
`--config` (or `EMMA_CONFIG`) when you must log in, and never print, log or
commit the secret.

## Recipes

```sh
# Who am I, and may I write? (writes need permissionLevel MANAGE)
emma whoami -o json

# Log in without a terminal
printf '%s\n' "$EMMA_CLIENT_SECRET" | emma auth login --contour dev \
  --client-id "$EMMA_CLIENT_ID" --client-secret-stdin --context dev -o json

# Remove a context without a terminal
emma auth logout --context dev --yes -o json
```

### Create something: accounts → cheapest → template → check → apply

```sh
# 1. Which provider accounts may the plan name? (needs MANAGE; exit 6 below it)
emma provider accounts -o json
#    .items[]: {providerCode, connectorName, providerAccountId, providerAccountIds}.
#    providerAccountId is set where the platform derives it (one account);
#    else pick one of providerAccountIds and --set it below.

# 2. Where is it cheapest? Places cheapest first, one row per place
#    (--per-place N: up to N machines per place, each its own row).
emma product cheapest virtual-machine --cpu 2 --ram 4096 --limit 5 -o json
#    .items[]: {providerCode, dataCenterName, providerComputeType, cpuType,
#    cpuCount, ramSizeMb, monthlyAmount, currency, chosenConfiguration}.
#    The compute types sold at one place: emma product types virtual-machine
#    --provider P --location L -o json (cheapest first, no price).
read -r P L T <<< "$(emma product cheapest virtual-machine --cpu 2 --ram 4096 --limit 1 -o name)"

# 3. A plan file of the machine and every line the platform says it needs
#    (volume, security group, subnet, subnetwork, network…), linked, at the
#    chosen place. Set the machine's own values here: the platform derives the
#    other lines' values from them (the volume's size and disk type from the
#    compute type) and fills providerAccountId where it derives it.
VM='products[virtual-machine].attributes'
emma product template virtual-machine --provider "$P" --location "$L" --name agent-vm \
  --set "$VM.providerComputeType=$T" --set "$VM.cpuType=SHARED" \
  --set "$VM.cpuCount=2" --set "$VM.ramSizeMb=4096" -o yaml > vm.yaml
#    Use the cpuType, cpuCount and ramSizeMb of the row you picked.
#    Several accounts: add --set "products[*].attributes.providerAccountId=ID".
#    Reuse a running instance instead of creating it, and what only it needed:
#    add --use subnet=INSTANCE_ID (any productKey of a line).

# 4. Fill what is left ("<required: …>"; plan check names the --set path),
#    and check: saves nothing, exits 0 when the check ran.
emma plan check -f vm.yaml -o json --set 'products[subnet].attributes.cidr=10.20.0.0/24'
#    Go on only if .isExecutable is true; else read .blockers and .openAttributes.
#    Address lines by productKey (products[subnet]) or index; products[*].attributes.KEY
#    sets KEY on every line that has it.

# 5. Save, order and wait, with the same --set flags.
emma apply -f vm.yaml --set 'products[subnet].attributes.cidr=10.20.0.0/24' \
  --yes --wait --timeout 30m -o json
#    stdout: {"plan": …, "order": {"orderId": …}, "progress": {"status": "completed"}}
```

- `provider accounts`, `product types`, `product cheapest` and `product
  template` need MANAGE: exit 6 with `status` 403 means the app's level is
  too low; stop and tell the user.
- `product cheapest` lists each place's cheapest machine; `--per-place N`
  (1–10) lists up to N there, each a row of its own with the place repeated,
  all rows ranked by price (group by providerCode + dataCenterName). A place
  that sells nothing at the shape is left out; one may list fewer than N.
- `apply` exit 2 with `code` `PLAN_NOT_EXECUTABLE`: the plan had blockers
  (`details.blockers`); apply deleted the plan it saved. Fix the file.
- `apply`/`plan order` exit 2 with `code` `CONFLICT` and
  `details.reason` `ERR_PLAN_CHANGED_RECONFIRM`: the plan changed after it was
  shown (`details.plan` is the new one, with its price). `--yes` never orders
  a changed plan: show the new price to the user, then
  `emma plan order ID --projection-token TOKEN --yes`, where TOKEN is
  `details.plan.projectionToken`.
- Exit 4 after `--wait`: the order is still running; stdout has its
  `orderId`. Do not apply again.
- Exit 5: the order may have been placed; `details.idempotencyKey` names the
  attempt. Check the project's orders before ordering again.

### Two steps, to show the price first

```sh
plan=$(emma plan create -f vm.yaml -o json)          # price under .projection.costDelta
id=$(jq -r .planId <<<"$plan"); token=$(jq -r .projectionToken <<<"$plan")
emma plan order "$id" --projection-token "$token" --yes --wait -o json
```

### Find an instance, check what it allows, reboot it

```sh
# 1. Find it: every product is an instance; filter by product key.
emma instance list --product virtual-machine -o json \
  | jq -r '.items[] | select(.attributes[]? | .attributeKey == "name" and .value == "web-1") | .productInstanceId'

# 2. What may be done now? Go on only if REBOOT has isEligible true;
#    else ineligibilityReason says why (UNSETTLED_STATUS: wait and re-check;
#    WRONG_PRODUCT_STATE: requiredProductState names the state it needs).
emma instance operations "$id" -o json | jq '.operations[] | select(.operationType == "REBOOT")'

# 3. Reboot and wait. Branch on the exit code:
emma instance reboot "$id" --wait --timeout 15m -o json
#    0: done. stdout {action, order, progress, instance, instanceState}.
#    3: ORDER_FAILED (the order failed, whatever state the machine reads:
#       POWERED_ON proves nothing for a reboot) or INSTANCE_NOT_IN_TARGET_STATE
#       (the order completed, the machine is not POWERED_ON): exit 3: the order
#       failed; read stderr .details.state and the instance
#       (`emma instance get`) before acting, and tell the user.
#    4: still running: `emma order wait <order id from stdout> -o json`.
```

`pause` aims at `POWERED_OFF` (or `SUSPENDED`/`PAUSED`), `resume` and
`reboot` at `POWERED_ON`. Without `--wait` the commands return the order at
once (`{action, order}`).

### Delete an instance

```sh
emma instance delete "$id" --yes --wait -o json
#   0: deleted. 2 with code NOT_FOUND: it did not exist; nothing was ordered.
#   1 without --yes: the CLI never asks without a terminal.
```

### Follow an order

```sh
emma order wait "$order" --timeout 30m -o json   # stdout: the order's progress
case $? in
  0) ;;                                            # completed
  3) ;;                                            # failed: stderr .details.statusReason
  4) ;;                                            # still running: wait again later, never re-order
  5) ;;                                            # no usable answer (5xx, network): retry the wait
esac
emma order changes "$order" -o json                # what it did to each instance
emma order list --stage ATTENTION -o json          # the project's failed orders
```

`order wait` and `order get` only read: they are safe to repeat.

### Presets

```sh
emma product get network -o json | jq '{productId, nodeVersionId}'   # pins for the file
emma preset create -f preset.yaml -o json       # placed in your project unless the file names a scope
emma preset list --type ORDER_TEMPLATE -o json
emma preset delete "$preset" --yes -o json
```

## Working on this repository

- `make all` (build, vet, lint, test) must pass; `make cover` stays ≥ 90 %.
- Exit codes are mapped in one place: `internal/exitcode`. Add a row there,
  with a test, before a command returns a new kind of error.
- Commands take their streams and environment from `cli.App`; tests run them
  against the fake gateway in `internal/testutil` and must not reach the
  network.
