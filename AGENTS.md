# Driving emma from an agent

Rules for scripts and AI agents that run the `emma` CLI.

## Always

- Pass `-o json`. Parse stdout as JSON; table output changes without notice.
- Branch on the exit code, not on message text:

  | Code | Name | Do |
  |---|---|---|
  | 0 | OK | done |
  | 1 | USAGE | fix the command line (the message names the flag); do not retry as is |
  | 2 | API_REFUSAL | the API refused: read `code` and `details` from stderr, change the request |
  | 3 | ORDER_FAILED | the order failed (`code` `ORDER_FAILED`: read `details.statusReason`), or a day-2 order completed but the instance is not in its target state (`INSTANCE_NOT_IN_TARGET_STATE`: read `details.state`); nothing to retry blindly |
  | 4 | TIMEOUT | an order was placed and is not finished: still running at `--timeout`, interrupted by Ctrl-C or SIGTERM while waiting, or stuck in `accept_failed` for more than 3 minutes (`ORDER_ACCEPT_STALLED`; `details.orderId`, `details.status`): `emma order wait ID` again, or `emma order get ID` later; never re-order. `emma microvm exec --timeout`: the command ran past it and was terminated (`details.killed`, `details.status`); child processes may still run |
  | 5 | OUTCOME_UNKNOWN | outcome unknown, or no usable answer: see "Exit 5" below before acting again |
  | 6 | AUTH | credentials or permission, or the project read answered 404 or gave no usable project group: stop and tell the user; retrying will not help |
  | 7 | COMMAND_FAILED | `emma microvm exec`: the command ran in the microVM and exited non-zero (`details.exitCode`); the CLI and the microVM are fine |
  | 130 | INTERRUPTED | interrupted by SIGINT before anything was written (`INTERRUPTED`, "nothing was ordered"): nothing to clean up; run it again if still wanted. `emma microvm exec` (`details.killed`): the command was terminated in the microVM; check its effect before running it again. A second Ctrl-C or SIGTERM while it is being terminated ends the CLI at once, with no document and no `details.killed`: the command may still run |
  | 143 | INTERRUPTED | the same for SIGTERM |

- On failure, stderr under `-o json` is one document:
  `{"error": "...", "status": 403|null, "code": "FORBIDDEN", "details": {...}|null}`.
  Writing it waits at most 1 s: a stderr nobody reads loses it, and it does
  not hold back the exit code. Documents on stdout are written in full.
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
# Who am I, and may I write? (writes need permissionLevel MANAGE;
# empty means the token does not say: the API decides per project)
emma whoami -o json
#    An app granted several projects or the whole company has no project of
#    its own: exit 1 until EMMA_PROJECT_ID and EMMA_PROJECT_GROUP_ID (or the
#    context's project and project-group) name one; its permissionLevel is "".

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

### Exit 5: look first, then replay

Exit 5 has four shapes; `code` and `details` tell them apart.

- `code` `NO_USABLE_ANSWER` (a read, or a write refused before it ran: 5xx, 429,
  network, an HTML page): nothing was written, so retrying is safe. Wait
  `details.retryAfterSeconds` when present, else back off 5 s, doubling to 60 s,
  and give up after a few tries. Exception, `emma microvm exec`: when the message
  starts "the runtime reports that nothing was started in the microVM", no
  command was started as far as the CLI can tell but it cannot prove it, so do
  not retry a command that is not idempotent before checking its effect.
- `details.idempotencyKey` is set: the write may have happened. Do not order
  again with a new key. Look first: `emma order list -o json`. If the order is
  not there, replay it with the same key:

  ```sh
  emma plan order "$planId" --idempotency-key "$key" --projection-token "$token" --yes --wait -o json
  # planId, projectionToken and idempotencyKey are all in stderr .details
  ```

  The replay reads no plan and returns the same order if the first call got
  through. Exit 2 `CONFLICT` on it means the key was used for a different
  request: stop and tell the user. `ERR_ORDER_IN_PROGRESS`: wait a few seconds
  and replay the same key.
- `plan delete` or `preset delete` exit 5 (`code` `OUTCOME_UNKNOWN`, `details.planId` or
  `details.presetId`): the delete may have been processed. Check with
  `emma plan get ID` or `emma preset get ID`; 404 means it is gone. Running the
  delete again is harmless (404 when it is done).
- `plan create` or `apply` exit 5: the plan may be saved. `emma plan list -o json`
  shows it; delete a duplicate with `emma plan delete`. Running `plan create`
  again is safe.
- `preset create` exit 5: `emma preset list --key <presetKey> -o json` (the key is in
  `details.presetKey`); a second create meets the permanent key and fails 409.

`instance pause|resume|reboot|delete` take `--idempotency-key` too. Replaying a
delete whose first call got through answers "product instance does not exist":
that is exit 2 and the message says nothing new was ordered; confirm with
`emma order list`.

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
#    4: still running (or stuck in accept_failed over 3 minutes,
#       ORDER_ACCEPT_STALLED): `emma order wait <order id> -o json` or
#       `emma order get <order id>`; never reboot again.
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

### Run a command in a microVM

```sh
# The normal emma login, with the OPERATE permission on the project.
# The microVM is a product instance: order it (product key `micro-vm`), then
id=$(emma order changes "$order" -o name)
emma microvm exec "$id" -o json -- sh -c 'python3 --version'
#   0: done. stdout {instanceId, sandboxId, exitCode, stdout, stderr[, truncated][, warnings]}.
#   7: COMMAND_FAILED: the command exited non-zero; read stdout .exitCode
#      and .stderr. The microVM is fine; fix the command.
#   2: nothing was started. NOT_A_MICROVM: the instance has no sandboxId (not
#      a microVM, or its order has not completed). Else read stderr .status:
#      404: the instance or its microVM is gone. 422 "not powered on": it is
#      paused; exec never resumes it: `emma instance resume "$id" --wait`,
#      then run again. Other 422: it has reached its maximum run time, is
#      being changed, or paused by itself and is still listed as running
#      (resume is then refused too). For these and any other status: read
#      .error and tell the user. MICROVM_REFUSED (.status null): the microVM
#      refused the command itself: read .error and fix the command.
#   6: the login is refused or lacks OPERATE (a service app with FULL_ACCESS
#      is refused too): tell the user. Companies in some account states are
#      refused as well: read .status and .error and tell the user.
#   5 NO_USABLE_ANSWER: no usable answer before the command was sent, or it
#      could not be sent: nothing was started, retrying is safe. A platform
#      error body may put its own .code there instead; only OUTCOME_UNKNOWN
#      says the command may have run. But when the
#      message says the runtime reports that nothing was started, a retry is
#      not promised safe: verify first when the command is not idempotent.
#   5 OUTCOME_UNKNOWN: the command was sent and no clear answer came, or its
#      output broke off, among others because the platform cuts the connection
#      after 1 hour; it may have run or still be running. .status may be a
#      4xx, also 404: it does not show that nothing was started or that the
#      microVM is gone. Check its effect before running it again.
#   4 TIMEOUT (--timeout D only): the command ran past D and was terminated
#      (SIGTERM, SIGKILL 5 s later); details.killed, details.status; the
#      document on stdout keeps its output. Child processes may still run.
#      A D whose padded deadline passes 9999999999 ms exits 1 before anything
#      is sent.
#   130/143 INTERRUPTED, details.killed: Ctrl-C/SIGTERM terminated the
#      command in the microVM the same way. A second Ctrl-C/SIGTERM during
#      that ends the CLI at once (shell status 130/143): no document, no
#      details.killed, and the command may still be running: check it.
#   5 OUTCOME_UNKNOWN "may still be running": the CLI tried to terminate the
#      command and did not see it end (the signal was refused, too slow, or
#      ignored); or the microVM paused or is gone (the message names the
#      refused lifetime extension). Check before running it again.
#   5 OUTCOME_UNKNOWN "could not write the command's output": the CLI's
#      stdout or stderr failed (a full disk) and the CLI tried to terminate
#      the command; it may still be running or may have ended: check
#      before running it again. A write that fails while --timeout or
#      Ctrl-C already terminates the command keeps exit 4/130/143 and warns
#      that the output is cut short; one that fails on the final -o json or
#      -o yaml document keeps a confirmed exit (4/130/143/7) and adds the
#      write error to the message (with exit 0 the write error is exit 1).
#      A stalled stdout or stderr reader does
#      not hold off --timeout or Ctrl-C; output during the kill is then cut
#      short, with one warning. Its warnings on stderr and the final error are
#      each waited for at most 1 s: none of them holds back the exit code.
#   stdout .warnings (stderr .details.warnings on an error): the platform
#      refused to extend the microVM's lifetime; the command ran on, but the
#      microVM may pause under a long command.
#   stdout .truncated true: stdout or stderr went past 16 MiB and the rest
#      was dropped; send big output to a file in the microVM and read it in parts.
emma instance delete "$id" --yes --wait -o json   # delete by order, as any instance
```

The command runs without a shell (`-- sh -c '…'` for one) and gets no stdin.
The CLI keeps the microVM alive while the command runs; there is no default
time limit, so give `--timeout` to a command that may hang. The platform cuts
the connection of a command after 1 hour, whatever `--timeout` says.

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
