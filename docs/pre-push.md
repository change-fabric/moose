# make pre-push

`make pre-push` runs the CI checks that fail most often, on your machine,
before you push. It stops at the first failure, prints the failing command,
and prints the time each step took plus a summary.

Steps, in order:

1. `make docs-check`, `make vet`, `make cover` (the coverage ratchet against
   `origin/main`; never edit `coverage/go-floors.txt` to pass it) and
   `make license-check`. Always.
2. `terraform fmt -check` and `make tf-validate`, when `deploy/terraform/`
   changed.
3. `make web-typecheck web-test web-drift`, when `web/` changed
   (`make web-install` first when `web/node_modules` is missing or was installed
   from a different `package-lock.json`; same for `test/web`).
4. The affected Playwright specs only, in Chromium, for the Google-only and
   `email.microsoft.enabled` stacks. WebKit and the full suite stay in CI.

Changed paths are the diff against `origin/main` (override with
`PRE_PUSH_BASE`) plus uncommitted and untracked files.

## Path to spec mapping

`scripts/pre-push --specs PATH...` prints the specs a set of paths maps to.

| Changed path | Specs |
| --- | --- |
| `internal/approver/`, `web/src/approvals/` | approvals, bulk-review, history, history-trust, send, routes, layout |
| `internal/accounts/`, `web/src/accounts/` | accounts, enable-send, connect-oauth, forms.errors |
| `internal/email/` | send, attachments, bulk-review, history |
| `internal/oauthas/`, `internal/auth/` | signin, connect-oauth |
| `internal/webui/`, `internal/secheaders/` | routes, layout |
| `test/web/<name>.spec.ts` | that spec |
| `web/src/shell/`, `web/src/main.tsx`, `test/web/fixture/`, Playwright config | every spec |

The committed bundle under `internal/webui/app/` maps to nothing: it follows
`web/src`. `scripts/pre-push_test.sh` checks the mapping and runs first in
`make test`. Add a row there when you add a spec or a web area.
