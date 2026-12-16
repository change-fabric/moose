# Browser tests

Playwright specs for the Accounts and Approvals workspace, run in the pinned
`mcr.microsoft.com/playwright` image (Chromium and WebKit) through
`scripts/playwright`. Only Docker runs on the host.

```
make e2e-web screens a11y-web web-size
```

| Target | What it runs |
| --- | --- |
| `e2e-web` | every flow in `*.spec.ts`, in each project |
| `screens` | `screens.spec.ts`: every screen at 320, 390, 768, 1280 and 1440, light and dark, to `screenshots/<commit>/<project>-<width>-<scheme>-<state>.png` with a manifest naming environment, fixture and commit |
| `a11y-web` | `scripts/axe-pages.mjs --spa`: axe-core over the workspace states in browserless Chromium |
| `web-size` | the initial JS gzip budget |

A project is a browser and a provider set: `chromium-google`, `chromium-microsoft`,
`webkit-google`, `webkit-microsoft`. `E2E_PROJECTS="webkit-google"` narrows a run.

## The stack

`fixture/` is a moose-email plus moose-approver stack on one origin over sqlite,
a local sealer and fake provider adapters, seeded with accounts in every state
(custom near-white and near-black colors, a very long address, reconnect,
partial calendar, Microsoft read-only and personal tenant on the
`microsoft.enabled` set) and a pending queue and history. It is never built into
a release. The fake providers' sign-in pages are on https origins of their own
(`-provider-listen`, a self-signed certificate), as real ones are, so the page's
`form-action` policy is tested too. Control routes under `/__fixture/` reset it, sign a browser in, move
its clock, decide a request out of band, report an outcome, and answer WebAuthn
options with a software passkey.

The page's own script runs the real WebAuthn ceremony: the stand-in
(`PASSKEY_STUB` in `lib.ts`) replaces only `navigator.credentials.get`, and the
stack verifies a real signature over the challenge it issued. WebKit has no
virtual authenticator, so every browser uses the stand-in except
`real-passkey.spec.ts`, which enrolls and signs in through Chromium's own
virtual authenticator.

## Not run in a real device

Safari on a physical iPhone (safe-area insets, the on-screen keyboard, pinch
zoom) is not available to CI. WebKit here stands in for it: the keyboard is
emulated by shrinking the viewport and the sticky bar is asserted to stay inside
it.
