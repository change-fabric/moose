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
The mapping is conservative so it cannot drift as specs are added: the web
fixture links most of `internal/`, so a change under `internal/`, `cmd/`,
`web/` or the `test/web` support files (`lib.ts`, `states.ts`, `fixture/`,
the Playwright config) runs every spec in Chromium. A change to one
`test/web/<name>.spec.ts` runs that spec. Drive code (`internal/drive/`,
`cmd/moose-drive*`, the relay proxy), docs and deploy files run none.

`screens.spec.ts` is excluded on purpose: the default Playwright config
ignores it (it needs `MOOSE_E2E_SET=screens`, as `make screens` sets), and CI
runs it. `scripts/pre-push --excluded` lists exclusions with their reasons.

`scripts/pre-push_test.sh` runs first in `make test`. It checks the mapping
and fails when a spec under `test/web` is neither reachable from a path nor
excluded with a reason.
