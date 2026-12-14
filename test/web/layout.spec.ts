import { type Page } from "@playwright/test";
import { expect, openApprovals, row, SCHEMES, setScheme, test, WIDTHS } from "./lib";
import { STATES } from "./states";

// For every screen, at 320, 390, 768, 1280, 1440 and 2000, light and dark: nothing
// scrolls sideways, every control is at least 44 by 44 CSS px, and the
// approval bar stays on screen at every scroll position (including with the
// on-screen keyboard emulated).
const MIN = 44;

// targets lists the controls smaller than 44 px in either direction.
async function small(page: Page): Promise<string[]> {
  return page.evaluate((min) => {
    const out: string[] = [];
    const sel = 'button, a[href], [role="tab"], [role="radio"], [role="checkbox"], input[type="checkbox"], input[type="radio"], input[type="text"], input[type="search"], input[type="color"], select, summary';
    for (const el of Array.from(document.querySelectorAll<HTMLElement>(sel))) {
      const cs = getComputedStyle(el);
      if (cs.display === "none" || cs.visibility === "hidden" || el.closest("[hidden], [inert]")) continue;
      if (el.closest(".sr-only") || el.classList.contains("sr-only")) continue;
      // A link inside a sentence is an inline target (WCAG 2.5.8 exception).
      if (el.tagName === "A" && cs.display === "inline" && el.closest("p, li, dd")) continue;
      // A checkbox or radio is the label's target when it sits inside one.
      const box = (el.closest("label") ?? el).getBoundingClientRect();
      if (box.width === 0 || box.height === 0) continue;
      // Off screen inside a scroller still counts; clipped to nothing does not.
      if (box.width < min - 0.5 || box.height < min - 0.5) {
        const name = el.getAttribute("aria-label") || (el.textContent ?? "").trim().replace(/\s+/g, " ").slice(0, 30) || el.tagName;
        out.push(`${el.tagName.toLowerCase()}[${name}] ${Math.round(box.width)}x${Math.round(box.height)}`);
      }
    }
    return out;
  }, MIN);
}

for (const state of STATES) {
  test(`layout: ${state.name} does not scroll sideways and every control is 44px at every width and in both schemes`, async ({ page, stack }) => {
    await stack.reset({ corpus: state.corpus ?? "small" });
    if (state.signedIn !== false) await stack.signIn();
    await page.setViewportSize({ width: 1280, height: 900 });
    await state.open(page, stack);
    const problems: string[] = [];
    for (const width of WIDTHS) {
      for (const scheme of SCHEMES) {
        await page.setViewportSize({ width, height: width < 768 ? 800 : 900 });
        await setScheme(page, scheme);
        await page.waitForTimeout(60);
        const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
        if (over > 0) problems.push(`${width} ${scheme}: page is ${over}px wider than the viewport`);
        for (const s of await small(page)) problems.push(`${width} ${scheme}: ${s}`);
      }
    }
    // Report each distinct problem once per width, not once per scheme.
    expect([...new Set(problems.map((p) => p.replace(/ (light|dark):/, ":")))]).toEqual([]);
  });
}

test("the approval bar is on screen at every scroll position of a long request, on a phone", async ({ page, stack }) => {
  await stack.signIn();
  await page.setViewportSize({ width: 390, height: 800 });
  await openApprovals(page);
  await row(page, /Proposal with all recipients/).click();
  const bar = page.getByRole("group", { name: "Decide this request" });
  const scroller = page.locator("[data-scroll]");
  const inView = async () => {
    const b = await bar.boundingBox();
    const vh = await page.evaluate(() => window.innerHeight);
    expect(b, "the bar has a box").not.toBeNull();
    expect(b!.y).toBeGreaterThanOrEqual(0);
    expect(b!.y + b!.height).toBeLessThanOrEqual(vh + 0.5);
    await expect(bar.getByRole("button", { name: /^Approve/ })).toBeInViewport({ ratio: 1 });
  };
  const max = await scroller.evaluate((e) => e.scrollHeight - e.clientHeight);
  expect(max, "the body is long enough to scroll").toBeGreaterThan(300);
  for (const frac of [0, 0.25, 0.5, 0.75, 1]) {
    await scroller.evaluate((e, f) => (e.scrollTop = f * (e.scrollHeight - e.clientHeight)), frac);
    await inView();
  }
  await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
  await inView();
});

test("with the on-screen keyboard up (a short viewport) the bar and its buttons stay reachable", async ({ page, stack, browserName }) => {
  await stack.signIn();
  await page.setViewportSize({ width: 390, height: 800 });
  await openApprovals(page);
  await row(page, /Proposal with all recipients/).click();
  // A phone keyboard takes about 55% of the height: the layout viewport shrinks.
  await page.setViewportSize({ width: 390, height: 360 });
  await page.waitForTimeout(100);
  const bar = page.getByRole("group", { name: "Decide this request" });
  const b = await bar.boundingBox();
  expect(b).not.toBeNull();
  expect(b!.y + b!.height, `${browserName}: the bar is inside the shortened viewport`).toBeLessThanOrEqual(360.5);
  for (const name of [/^Approve/, "Deny"]) {
    const btn = bar.getByRole("button", { name });
    await expect(btn).toBeInViewport({ ratio: 1 });
    const box = await btn.boundingBox();
    expect(box!.height).toBeGreaterThanOrEqual(MIN - 0.5);
  }
  // The detail still scrolls above the bar rather than behind it.
  const scroll = await page.locator("[data-scroll]").boundingBox();
  expect(scroll!.y + scroll!.height).toBeLessThanOrEqual(b!.y + 1);
});

// The audit must be able to fail: a 20 px button, a link-sized box and a page
// wider than the viewport are each reported.
test("the 44px and overflow audit reports a control that is too small and a page that is too wide", async ({ page, stack }) => {
  await stack.signIn();
  await openApprovals(page);
  expect(await small(page)).toEqual([]);
  await page.evaluate(() => {
    const b = document.createElement("button");
    b.textContent = "tiny";
    b.style.cssText = "width:20px;height:20px;display:block";
    document.body.append(b);
    const w = document.createElement("div");
    w.style.cssText = "width:3000px;height:1px";
    document.body.append(w);
  });
  expect((await small(page)).join(" ")).toContain("button[tiny] 20x20");
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeGreaterThan(0);
});

// On a wide monitor each screen's content sits in the middle of the space it
// has (beside the rail, or inside the detail pane), not against its left edge:
// the gap on the left and the gap on the right differ by at most 24px.
const BALANCED: { state: string; content: string; within?: string }[] = [
  { state: "accounts", content: ".accounts" },
  { state: "accounts-attention", content: ".accounts" },
  { state: "approvals-detail", content: ".detail-scroll > *", within: ".appr-detail" },
  { state: "approvals-empty", content: ".pane-empty", within: ".appr-detail" },
  { state: "approval-standalone", content: "main" },
  { state: "signin-queue", content: "main" },
  { state: "signin-dashboard", content: "main" },
  { state: "register-invalid", content: "main" },
];

for (const { state: name, content, within } of BALANCED) {
  test(`layout: ${name} is horizontally centered at 1440 and 2000`, async ({ page, stack }) => {
    const state = STATES.find((s) => s.name === name)!;
    await stack.reset({ corpus: state.corpus ?? "small" });
    if (state.signedIn !== false) await stack.signIn();
    await page.setViewportSize({ width: 1280, height: 900 });
    await state.open(page, stack);
    for (const width of [1440, 2000]) {
      await page.setViewportSize({ width, height: 900 });
      await page.waitForTimeout(60);
      const gaps = await page.evaluate(([sel, box]) => {
        const el = document.querySelector(sel)!.getBoundingClientRect();
        let left = 0;
        let right = document.documentElement.clientWidth;
        if (box) {
          const b = document.querySelector(box)!.getBoundingClientRect();
          left = b.left;
          right = b.right;
        } else {
          const nav = document.querySelector(".nav");
          if (nav && getComputedStyle(nav).display !== "none") left = nav.getBoundingClientRect().right;
        }
        return { left: Math.round(el.left - left), right: Math.round(right - el.right) };
      }, [content, within ?? ""] as const);
      expect(Math.abs(gaps.left - gaps.right), `${width}: left gap ${gaps.left}px, right gap ${gaps.right}px`).toBeLessThanOrEqual(24);
    }
  });
}

test("on a phone the standalone approval shows the start of the message above the decision bar", async ({ page, stack }) => {
  const state = STATES.find((s) => s.name === "approval-standalone")!;
  await page.setViewportSize({ width: 390, height: 800 });
  await state.open(page, stack);
  const body = (await page.locator("pre.body").first().boundingBox())!;
  const bar = (await page.locator("#decide").boundingBox())!;
  // At least four lines (4 x 24px) of the message sit above the bar's top edge.
  expect(bar.y - body.y, `message top ${Math.round(body.y)}px, bar top ${Math.round(bar.y)}px`).toBeGreaterThanOrEqual(96);
});

for (const [label, width, height] of [["desktop", 1280, 900], ["phone", 390, 800]] as const) {
  test(`deny and approve share width and height on ${label}`, async ({ page, stack }) => {
    await stack.signIn();
    await page.setViewportSize({ width, height });
    await openApprovals(page);
    await row(page, /Proposal with all recipients/).click();
    const bar = page.getByRole("group", { name: "Decide this request" });
    const a = await bar.getByRole("button", { name: /^Approve/ }).boundingBox();
    const d = await bar.getByRole("button", { name: "Deny" }).boundingBox();
    expect(a && d, "both buttons have a box").toBeTruthy();
    expect(Math.abs(a!.width - d!.width)).toBeLessThanOrEqual(1);
    expect(Math.abs(a!.height - d!.height)).toBeLessThanOrEqual(1);
  });
}
