// screenshots/crests.png for the README: every crest in web/internal/factions/heraldry.json on a
// shield, with the name players type after /faction crest. Shields are drawn as the site draws
// them (same shape, fonts and text-presentation selector), in a few of the palette's pairings.
//   node crests.js <puppeteer dir> <chrome> <out png>
const fs = require("fs");
const path = require("path");
const [, , pupDir, chrome, out] = process.argv;
const puppeteer = require(pupDir);

const heraldry = JSON.parse(fs.readFileSync(path.join(__dirname, "../../../web/internal/factions/heraldry.json"), "utf8"));
const hex = Object.fromEntries(heraldry.colors.map((c) => [c.name, c.hex]));
// Field and charge, as a leader might choose them; cycled across the crests.
const pairs = [["gules", "or"], ["azure", "argent"], ["vert", "or"], ["sable", "argent"], ["purpure", "or"], ["teal", "argent"]];
const esc = (s) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;");

const cells = heraldry.crests.map((c, i) => {
  const [field, charge] = pairs[i % pairs.length];
  return `<figure><span class="shield" style="background:${hex[field]};color:${hex[charge]}">${esc(c.glyph)}&#xFE0E;</span><figcaption>${esc(c.name)}</figcaption></figure>`;
}).join("");

const html = `<!doctype html><meta charset="utf-8"><style>
  body { margin: 0; padding: 20px 24px; background: #f3ead6; color: #2a2118; width: max-content; }
  main { display: grid; grid-template-columns: repeat(11, 72px); gap: 18px 8px; }
  figure { margin: 0; display: grid; justify-items: center; gap: 6px; }
  figcaption { font: 600 13px/1 "DejaVu Sans Mono", ui-monospace, monospace; }
  .shield {
    display: inline-grid; place-items: center; width: 1.3em; height: 1.55em; padding-bottom: 0.18em;
    clip-path: polygon(0 0, 100% 0, 100% 55%, 86% 80%, 50% 100%, 14% 80%, 0 55%);
    font: 400 34px/1 "DejaVu Sans", "Noto Sans Symbols 2", "Segoe UI Symbol", "Apple Symbols", sans-serif;
  }
</style><main>${cells}</main>`;

(async () => {
  const browser = await puppeteer.launch({ executablePath: chrome, args: ["--no-sandbox"], headless: true });
  const page = await browser.newPage();
  await page.setViewport({ width: 1200, height: 400, deviceScaleFactor: 2 });
  await page.setContent(html, { waitUntil: "load" });
  await page.evaluate(() => document.fonts.ready);
  const body = await page.$("body");
  await body.screenshot({ path: out });
  await browser.close();
})();
