import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { SCHEMES, setScheme, test, WIDTHS } from "./lib";
import { STATES } from "./states";

// The screenshot matrix: every screen at 320, 390, 768, 1280, 1440 and 2000 in light
// and dark, in each browser and provider set. Files are
//   screenshots/<commit>/<project>-<width>-<scheme>-<state>.png
// with manifest.json beside them naming the environment (browser and provider
// set), the fixture corpus and the commit each image was taken from, so a
// reviewer never compares images from different builds. CI uploads the
// directory as an artifact; it is not committed.
const taken: { file: string; project: string; environment: string; fixture: string; commit: string; state: string; width: number; scheme: string }[] = [];

test.afterAll(({}, info) => {
  const commit = taken[0]?.commit ?? "unknown";
  const dir = join(info.config.rootDir, "screenshots", commit);
  mkdirSync(dir, { recursive: true });
  writeFileSync(join(dir, `manifest-${info.project.name}.json`), JSON.stringify(taken, null, 2) + "\n");
});

for (const state of STATES) {
  test(`screens: ${state.name}`, async ({ page, stack }, info) => {
    const fixture = state.corpus ?? "small";
    const meta = await stack.reset({ corpus: fixture });
    if (state.signedIn !== false) await stack.signIn();
    await page.setViewportSize({ width: 1280, height: 900 });
    await state.open(page, stack);
    const dir = join(info.config.rootDir, "screenshots", meta.commit);
    mkdirSync(dir, { recursive: true });
    for (const width of WIDTHS) {
      for (const scheme of SCHEMES) {
        await page.setViewportSize({ width, height: width < 768 ? 800 : 900 });
        await setScheme(page, scheme);
        await page.waitForTimeout(80);
        const file = `${info.project.name}-${width}-${scheme}-${state.name}.png`;
        await page.screenshot({ path: join(dir, file), animations: "disabled" });
        taken.push({ file, project: info.project.name, environment: `${info.project.name} (${meta.providers})`, fixture, commit: meta.commit, state: state.name, width, scheme });
      }
    }
  });
}
