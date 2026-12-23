// Opens the console as a person would and checks what its pages say.
// OUT gets a screenshot and the text of every page.
import { mkdirSync, writeFileSync } from 'node:fs';
import puppeteer from 'puppeteer-core';
// The address holds a secret path, so no output shows it.
const { CLASS, KUBE, OUT: out } = process.env;
const url = process.env.URL.replace(/\/$/, '');
const plain = s => String(s).replaceAll(url, '').replaceAll(new URL(url).pathname, '');
// Puppeteer's network errors name the address too.
process.on('uncaughtException', e => { console.log('CHECK FAILED: the browser: ' + plain(e.message)); process.exit(1); });
mkdirSync(out, { recursive: true });
const browser = await puppeteer.launch({ executablePath: '/usr/bin/google-chrome', args: ['--no-sandbox', '--lang=en-US'], defaultViewport: { width: 1440, height: 1100 } });
let failed = 0;
const ok = m => console.log('CHECK OK: ' + plain(m));
const bad = m => { failed++; console.log('CHECK FAILED: ' + plain(m)); };
const page = await browser.newPage();
const errors = new Set();
page.on('pageerror', e => bad('an error in the page: ' + String(e.message).slice(0, 300)));
page.on('console', m => m.type() === 'error' && errors.add('console: ' + m.text().slice(0, 200)));
page.on('response', r => r.status() >= 400 && errors.add(`HTTP ${r.status()} ${r.url().replace(url, '').slice(0, 160)}`));
const text = () => page.evaluate(() => document.body.innerText);
async function settle(want, timeout = 45000) {
  try {
    await page.waitForFunction(w => w.every(x => document.body.innerText.includes(x)), { timeout }, want);
  } catch { /* judged below */ }
  await new Promise(r => setTimeout(r, 1500));
}
async function look(name, want, without = []) {
  await settle(want);
  const t = await text();
  await page.screenshot({ path: `${out}/${name}.png`, fullPage: true });
  writeFileSync(`${out}/${name}.txt`, plain(`${page.url()}\n\n${t}\n`));
  const missing = want.filter(x => !t.includes(x)), extra = without.filter(x => t.includes(x));
  if (missing.length || extra.length) bad(`${name}: missing ${JSON.stringify(missing)}, unexpected ${JSON.stringify(extra)}; the page says: ${t.replace(/\s+/g, ' ').slice(0, 700)}`);
  else ok(`${name}: shows ${want.join(', ')}`);
  if (errors.size) console.log(plain(`  the browser logged on ${name}:\n    ` + [...errors].slice(0, 12).join('\n    ')));
  errors.clear();
}
async function click(label) {
  const done = await page.evaluate(l => {
    const e = [...document.querySelectorAll('a,button,[role=button]')].find(x => x.innerText.trim() === l);
    e?.click();
    return !!e;
  }, label);
  if (!done) bad(`nothing to click named ${label}`);
}
const go = p => page.goto(url + p, { waitUntil: 'domcontentloaded' });

// As the page of step 12 says: open the address, the cluster, then kurnik.
await go('/');
await look('1-front', ['kind-kurnik', 'team-a-owner']);
await click('kind-kurnik');
await page.waitForFunction(() => [...document.querySelectorAll('a,button,[role=button]')].some(x => x.innerText.trim() === 'kurnik'), { timeout: 45000 }).catch(() => { /* the click says so */ });
await click('kurnik');
await look('2-admin-home', ['team-a', 'team-b', 'web', 'shop', 'lab', 'Ready', CLASS, 'one node without a cluster']);
await click('team-a');
await look('3-tenant', ['Tenant team-a', 'web', CLASS], ['shop']);
await click('web');
await look('4-cluster-page', ['Node pools', 'Nodes', 'pool-1', 'control plane', KUBE, '16 vCPUs, 32 GiB memory, 260 GiB disk', 'Running']);
await go('/c/kind-kurnik/kurnik/tenants/team-a/new-cluster');
await look('5-new-cluster', ['New cluster in tenant team-a', 'Kubernetes version', 'What the platform says']);
// A name, so the platform answers with a dry run.
await page.evaluate(() => document.getElementById([...document.querySelectorAll('label')].find(l => l.innerText.startsWith('Cluster name'))?.htmlFor)?.focus());
await page.keyboard.type('second');
await look('6-dry-run', ['Quota this cluster reserves']);
await go('/c/team-a-owner/');
await look('7-owner-home', ['Tenant team-a', 'web'], ['team-b', 'shop']);
await go('/c/team-a-owner/kurnik/clusters/tenant-team-a/web');
await look('8-owner-cluster', ['Node pools', 'Access', '198.51.100.20'], []);
await go('/c/team-a-owner/kurnik/clusters/tenant-team-b/shop');
await look('9-owner-foreign', ['Could not read cluster shop'], ['pool-1', '203.0.113.20']);
await browser.close();
process.exit(failed ? 1 : 0);
