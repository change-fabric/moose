# moose hosted pages design system

## Problem and users

One owner, usually on a phone, decides whether moose may send a specific email, from a specific account, right now. The same owner signs in to the dashboard and connects Gmail accounts from a laptop. Every page is a short decision: read, check the sending account, press one button. The pages are the approver (send, batch send, enable send, contact trust, dashboard sign-in, queue, result pages), the accounts page at /connect/google and the dashboard sign-in at /connect/login.

## Principles

1. Remove before adding: a rule, token or element stays only if a decision on the page needs it. [proposal]
2. One primary action per page, filled in the accent; everything else is an outline button or a link. [evidence: internal/approver/pages/views.go#page]
3. The FROM banner is the loudest thing on a send page, and nothing else borrows its colours. [evidence: internal/approver/pages/views.go#banner]
4. The three surfaces read as one product: one stylesheet base, one set of modules. [evidence: internal/webui/tokens.go#Base]
5. Danger is shown by the error tokens only, never by a new colour. [evidence: internal/webui/tokens.css#root]

## Tokens

Names and values come from the frozen handoff (section 4; the handoff is not committed, see docs/redesign/README.md for its sha256). The accent is the Change Fabric plum pair, `#714C8C` in light and `#B690CE` in dark, computed from the change-fabric site mixes; the handoff's provisional violet is replaced. [evidence: internal/webui/tokens.css#root]

| Role | Token | Light | Dark |
|---|---|---|---|
| Page | `--canvas` | #F8F8FA | #18191D [evidence: internal/webui/tokens.css#root] |
| Card | `--surface` | #FFFFFF | #22242A [evidence: internal/webui/tokens.css#root] |
| Quiet fill | `--surface-subtle` | #F0F0F4 | #2B2D34 [evidence: internal/webui/tokens.css#root] |
| Text | `--ink` | #282732 | #ECECF1 [evidence: internal/webui/tokens.css#root] |
| Secondary text | `--muted` | #62616D | #B2B1BC [evidence: internal/webui/tokens.css#root] |
| Hairline | `--border` | #DDDDE5 | #41434D [evidence: internal/webui/tokens.css#root] |
| Control edge | `--control-edge` | ink 55% on surface | ink 55% on surface [evidence: internal/webui/tokens.css#root] |
| Action, link, focus | `--accent`, `--focus` | #714C8C | #B690CE [evidence: internal/webui/tokens.css#root] |
| Text on accent | `--on-accent` | #FFFFFF | #1E1626 [evidence: internal/webui/tokens.css#root] |
| Accent tint | `--accent-soft` | accent 12% in surface | accent 20% in surface [evidence: internal/webui/tokens.css#root] |
| Success | `--success`, `--success-soft` | #34734B, #E8F3EB | #91CBA0, #23382B [evidence: internal/webui/tokens.css#root] |
| Danger | `--error`, `--error-soft` | #A4261B, #FFF0EE | #F49B95, #412725 [evidence: internal/webui/tokens.css#root] |
| Warning | `--warning`, `--warning-soft`, `--warning-border` | #795016, #FFF4E5, #D6AC70 | #F2CB8D, #3B3021, #8C693B [evidence: internal/webui/tokens.css#root] |

The handoff's subtle `--border` is not enough for an actionable control, so `--control-edge` (not in the handoff) carries every button and input edge at 3:1 or better. [evidence: internal/webui/tokens.css#root]
Scales: `--radius-sm/-/-lg/-sheet/-pill` (6, 8, 10, 16, 999px), `--space-1..8` on a 4px grid, `--text-xs..3xl` (12, 13, 14, 16, 20, 24, 28px), and the layout sizes `--rail`, `--content-max`, `--queue-width`, `--detail-max`, `--nav-height`, `--gutter`, `--target` (44px). [evidence: internal/webui/tokens.css#root]
The `--*-text`, `--*-ink` and `--background` names exist only so `color_check.rb` can pair a foreground with its surface; pages use the role names above. [evidence: internal/webui/tokens.css#root]

The account palette in internal/accounts/palette is data, not theme: it colours only the FROM banner and the account swatch. [evidence: internal/accounts/palette/palette.go#At]
Two literals stay outside the tokens on purpose: the QR code is black on white so phones can scan it, and swatch patterns overlay translucent black. [evidence: internal/webui/tokens.go#Tokens]

## Typography

System font stack only, no web fonts and no CDN: `--font` for everything, `--mono` for hashes, codes, hex values and message bodies; addresses read in the sans stack. [evidence: internal/webui/tokens.css#root]
Body 14/20, page heading 24/30 at weight 600, section heading 16/22 at weight 600, metadata 12 to 13px, all from the `--text-*` tokens. [evidence: internal/webui/tokens.go#Base]

## Spacing and layout

A 4px grid (`--space-1` to `--space-8`); gutters are `--gutter` (16px) on the Go pages. [evidence: internal/webui/tokens.go#Base]
Go pages keep one column, max 40rem; nothing changes shape between 320px and desktop except that flex rows wrap and, under 30rem, the banner keeps its monogram beside the name at a smaller size and the send details stay in label and value columns, so the message starts in the first screen of a phone. [proposal]
Surfaces are flat: a 1px `--border`, no shadow. [evidence: internal/webui/tokens.go#Base]
One radius, `--radius` (8px), for cards, buttons, inputs, swatches and the banner; chips are pills. [evidence: internal/webui/tokens.go#Base]

## Themes

Dark mode reassigns the same token names under `prefers-color-scheme`; the accent becomes `#B690CE`. System appearance only: no theme switch and no per-user accent. [evidence: internal/webui/tokens.css#root]

## Accessibility commitments

WCAG 2.2 AA on every page, checked by `make a11y-approver` (axe-core at 1280px and 320px, plus a no horizontal scroll check) over every hosted page. [evidence: Makefile#a11y-approver]
Targets are at least `--target` (44px), above the 24px minimum. [proposal]
A 2px `--focus` ring (equal to the accent) with a 2px offset on every focusable control. [evidence: internal/webui/tokens.go#Base]
Colour is never the only signal: the banner names its colour in text, the swatch has a text label, and look-alike warnings use text and a highlight. [evidence: internal/approver/pages/views.go#banner]

Contrast pairs from `color_check.rb` (`ruby ~/.claude/cf/bin/color_check.rb . --tokens internal/webui/tokens.css`): [evidence: internal/webui/tokens.css#root]

```
[light] --accent-ink on --accent: 6.74:1 (pass)
[light] --body-text on --background: 13.88:1 (pass)
[light] --subtle-text on --background: 5.74:1 (pass)
[light] --link-text on --background: 6.36:1 (pass)
[light] --danger-text on --background: 6.89:1 (pass)
[light] --field-edge-ink on --background: 3.31:1 (non-text, 3:1 needed)
[light] --accent-soft-text on --accent-soft: 12.35:1 (pass)
[light] --success-soft-text on --success-soft: 4.99:1 (pass)
[light] --error-soft-text on --error-soft: 6.6:1 (pass)
[light] --warning-soft-text on --warning-soft: 6.5:1 (pass)
[dark] --accent-ink on --accent: 6.57:1 (pass)
[dark] --body-text on --background: 14.92:1 (pass)
[dark] --subtle-text on --background: 8.29:1 (pass)
[dark] --link-text on --background: 6.58:1 (pass)
[dark] --danger-text on --background: 8.34:1 (pass)
[dark] --field-edge-ink on --background: 5.66:1 (non-text, 3:1 needed)
[dark] --accent-soft-text on --accent-soft: 9.32:1 (pass)
[dark] --success-soft-text on --success-soft: 6.73:1 (pass)
[dark] --error-soft-text on --error-soft: 6.47:1 (pass)
[dark] --warning-soft-text on --warning-soft: 8.4:1 (pass)
```

## Components

Four modules, used at every scale, all in `webui.Base`: page (`main` with an h1), card (`.card`), row (`dl` pairs or `ul.plain` items) and action row (`.actions`). A card holds rows and at most one action row; a page holds cards and one action row. [proposal]
Button: outline by default, `.primary` fills with the accent, `.danger` outlines in `--error`; the last confirm of a destructive action is filled with `--error`. Disabled is 55% opacity, used only next to text saying why. [evidence: internal/webui/tokens.go#Base]
Chip: a pill with a 1px current-colour edge; the approver tints flag chips with `--error-soft`. [evidence: internal/approver/pages/views.go#baseCSS]
Exceptions with a reason: the FROM banner (2px ink edge, palette fill, pattern strip, colour name text, screen-reader label, R7) and the look-alike warning (2px error edge) are louder than a card so they cannot be skimmed past. [evidence: internal/approver/pages/views.go#banner]

## Do and do not

Do put a page's one primary action last, after what it acts on. [proposal]
Do write state as a sentence in a card ("Nothing is waiting for approval."), not an icon. [evidence: internal/approver/pages/views.go#queue]
Do write an error as what happened, then what to do next, with one link or button back. [evidence: internal/accounts/connect/page.go#errTmpl]
Do not add a colour, font size, radius or gap that is not listed here; snap to the nearest step. [proposal]
Do not restyle a module per page; if a page needs a new look, change the module for all pages. [proposal]

## Open questions

None open. The sign-in page is one page: "Approve with passkey" is always the primary and runs the passkey prompt in place (passkeys sync between laptop and phone); the QR code is a secondary card shown only under `(hover:hover) and (pointer:fine) and (min-width:40rem)`, so phones never see it. Every sign-in (the queue sign-in, /connect/login and the dashboard-session approval) shares one layout, `webui.SignIn`: a 30rem column centered on both axes, the heading, a muted lead, then the card with a full-width passkey button. It is the one exception to 40rem, because it holds one card and one button.
