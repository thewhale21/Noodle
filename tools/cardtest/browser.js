// Stands in for the Edge app window on Linux: a headless Chromium on the card page.
// Commands arrive on stdin, one per line: "shot <file>", "click <selector>", "size", "hover <selector>".
const { chromium } = require('/opt/node22/lib/node_modules/playwright');
const fs = require('fs');
const readline = require('readline');
const [url, outdir, w, h, scheme] = process.argv.slice(2);
(async () => {
  const browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: +w, height: +h }, colorScheme: scheme || 'light', deviceScaleFactor: 2 });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
  await page.goto(url);
  fs.writeFileSync(`${outdir}/opened`, await page.title());
  const rl = readline.createInterface({ input: process.stdin });
  rl.on('line', async (line) => {
    const [cmd, ...rest] = line.split(' ');
    const arg = rest.join(' ');
    try {
      if (cmd === 'shot') await page.screenshot({ path: `${outdir}/${arg}.png` });
      else if (cmd === 'click') await page.click(arg, { timeout: 3000 });
      else if (cmd === 'hover') await page.hover(arg, { timeout: 3000 });
      else if (cmd === 'resize') { const [a, b] = arg.split('x'); await page.setViewportSize({ width: +a, height: +b }); }
      else if (cmd === 'errors') fs.writeFileSync(`${outdir}/errors.json`, JSON.stringify(errors));
      else if (cmd === 'text') fs.writeFileSync(`${outdir}/text.txt`, await page.evaluate(() => document.body.innerText));
      else if (cmd === 'quit') { await browser.close(); process.exit(0); }
      fs.writeFileSync(`${outdir}/ack-${cmd}`, String(Date.now()));
    } catch (e) { fs.writeFileSync(`${outdir}/err-${cmd}`, String(e)); }
  });
})();
