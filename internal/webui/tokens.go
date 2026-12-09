// Package webui holds the tokens and base styles shared by every page moose
// serves (the accounts page, the dashboard sign-in page and the approver), so
// the three read as one product. DESIGN.md beside this file is the rulebook.
package webui

import _ "embed"

// Tokens holds the handoff token set (the redesign handoff, section 4; see docs/redesign/README.md):
// canvas, surface and ink neutrals, the Change Fabric plum accent (#714C8C
// light, #B690CE dark), success, error and warning pairs, radius, space and
// type scales, and the layout sizes. Dark mode reassigns the same names under
// prefers-color-scheme. Two literals stay outside on purpose: the sign-in QR
// code is black on white so phones can scan it, and the account swatch
// patterns overlay translucent black. The --*-text, --*-ink and --background
// names are read by cf:color's color_check.rb, which pairs each foreground
// with the surface it sits on.
//
//go:embed tokens.css
var Tokens string

// Base is the stylesheet every Go page and the Vite build share: the page
// column, headings, the card, the definition list, the button, the chip and
// the action row. Type and space come from the --text-* and --space-* tokens
// on a 4px grid; surfaces are flat. Pages add only what is theirs.
const Base = `*{box-sizing:border-box}
body{margin:0;background:var(--canvas);color:var(--ink);font:var(--text-base)/20px var(--font)}
main{max-width:40rem;margin:0 auto;padding:var(--space-6) var(--gutter) var(--space-8)}
h1{font-size:var(--text-2xl);font-weight:600;line-height:30px;margin:0 0 var(--space-4)}
h2{font-size:var(--text-lg);font-weight:600;line-height:22px;margin:var(--space-6) 0 var(--space-2)}
a{color:var(--accent)}
.card{background:var(--surface);border:1px solid var(--border);border-radius:var(--radius);padding:var(--space-4);margin:var(--space-4) 0}
.card>:first-child{margin-top:0}
.card>:last-child{margin-bottom:0}
.note{color:var(--muted)}
.mono{font-family:var(--mono);overflow-wrap:anywhere}
dl{display:grid;grid-template-columns:max-content 1fr;gap:.25rem 1rem;margin:0}
dt{color:var(--muted)}
dd{margin:0;overflow-wrap:anywhere}
.chip{display:inline-block;border:1px solid currentColor;border-radius:var(--radius-pill);padding:0 var(--space-2);font-size:var(--text-xs)}
.actions{display:flex;flex-wrap:wrap;gap:.5rem;margin:1rem 0}
button,.btn{display:inline-flex;align-items:center;justify-content:center;min-height:var(--target);min-width:var(--target);padding:.5rem 1rem;font:inherit;font-weight:600;line-height:1.25;text-align:center;text-decoration:none;border-radius:var(--radius);border:1px solid var(--control-edge);background:var(--surface);color:var(--ink);cursor:pointer}
button.primary,.btn.primary{background:var(--accent);border-color:var(--accent);color:var(--on-accent)}
button.danger{border-color:var(--error);color:var(--error)}
button:disabled{opacity:.55;cursor:not-allowed}
[hidden]{display:none!important}
button:focus-visible,a:focus-visible,input:focus-visible,summary:focus-visible,textarea:focus-visible,pre:focus-visible{outline:2px solid var(--focus);outline-offset:2px}
@media (prefers-reduced-motion:no-preference){button{transition:background-color .15s,color .15s}}
@media (max-width:30rem){dl{grid-template-columns:1fr}dt{margin-top:.5rem}dt:first-child{margin-top:0}}
`

// SignIn is the one sign-in layout: the queue sign-in, the dashboard sign-in
// at /connect/login and the standalone dashboard-session approval all use it,
// so the same task looks the same wherever it starts. A 30rem column centered
// on both axes: heading, a muted lead, then a card whose primary button spans it.
const SignIn = `main.signin{max-width:30rem;min-height:100dvh;display:flex;flex-direction:column;justify-content:center}
main.signin h1{font-size:var(--text-3xl);line-height:34px}
main.signin .lead{color:var(--muted);margin:0 0 var(--space-4)}
main.signin .card .primary{width:100%;min-height:3.5rem;font-size:1.2rem}
main.signin .card .actions{margin:0}
main.signin .status{margin:var(--space-3) 0 0}
main.signin .status:empty{display:none}
`
