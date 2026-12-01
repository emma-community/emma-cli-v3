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
  | 3 | the order failed: read `details.statusReason`; nothing to retry blindly |
  | 4 | still running: wait again or read its status later; do not re-order |
  | 5 | outcome unknown: check (orders list, `details.idempotencyKey`) before acting again |
  | 6 | credentials or permission: stop and tell the user; retrying will not help |

- On failure, stderr under `-o json` is one document:
  `{"error": "...", "status": 403|null, "code": "FORBIDDEN", "details": {...}|null}`.
- Lists are `{"items": [...], "page", "size", "total"}`; use `-o name` for ids
  only, one per line.

## Never prompts

Without a terminal on stdin the CLI never asks. Whatever would ask exits 1
and names the flag:

- confirmations (`apply`, `plan order`, `plan delete`, `auth logout`) → `--yes`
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

### Create something: template → --set → check → apply

```sh
# 1. A starter plan file; placement from --provider/--location.
emma product template virtual-machine --provider AWS --location eu-west-3 \
  --name agent-vm -o yaml > vm.yaml

# 2. What may each attribute be? (JSON Schema; enum, minimum, maximum, required)
emma product schema virtual-machine -o json
emma product shapes virtual-machine -o json          # valid cpuCount × ramSizeMb pairs

# 3. Fill the "<required: …>" placeholders with --set (or edit the file),
#    and check: saves nothing, exits 0 when the check ran.
emma plan check -f vm.yaml -o json \
  --set 'products[0].attributes.providerAccountId=…' \
  --set 'products[0].attributes.cpuCount=2' --set 'products[0].attributes.ramSizeMb=4096'
#    Go on only if .isExecutable is true; else read .blockers and .openAttributes.

# 4. Save, order and wait, with the same --set flags.
emma apply -f vm.yaml --set … --yes --wait --timeout 30m -o json
#    stdout: {"plan": …, "order": {"orderId": …}, "progress": {"status": "completed"}}
```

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

## Working on this repository

- `make all` (build, vet, lint, test) must pass; `make cover` stays ≥ 90 %.
- Exit codes are mapped in one place: `internal/exitcode`. Add a row there,
  with a test, before a command returns a new kind of error.
- Commands take their streams and environment from `cli.App`; tests run them
  against the fake gateway in `internal/testutil` and must not reach the
  network.
