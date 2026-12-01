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

- confirmations → `--yes`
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

## Working on this repository

- `make all` (build, vet, lint, test) must pass; `make cover` stays ≥ 90 %.
- Exit codes are mapped in one place: `internal/exitcode`. Add a row there,
  with a test, before a command returns a new kind of error.
- Commands take their streams and environment from `cli.App`; tests run them
  against the fake gateway in `internal/testutil` and must not reach the
  network.
