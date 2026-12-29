/*
 * Copyright 2026 The kurnik authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

// Signs in to the web console of the management cluster (kurnik console install)
// as a person does: opens its address in Chrome, presses Sign In, fills in the
// form of the identity provider (Dex), and checks what the console then shows.
// For the check on kind and for the end-to-end suite (test/lab).
//
//   CONSOLE_URL=https://... PASSWORD=... node scripts/sign-in.mjs USER VIEW [NAME...]
//
// VIEW is what the user has to get:
//   owner NAME...     the page of their own tenants NAME, and no list of all
//   admin NAME...     the list of all tenants, NAME among them
//   nothing           neither: they are signed in, and own no tenant
// Of a name with ! in front, the user must get neither the tenant nor its clusters.
//
// The browser takes any certificate; CONSOLE_CA names the CA with which this
// checks the console's certificate first. Exit status 1: the user got something
// else; what the page showed is printed. CHROME names the browser, SHOTS a
// directory for screenshots.
import { readFileSync } from 'node:fs';
import https from 'node:https';
import puppeteer from 'puppeteer-core';

const url = process.env.CONSOLE_URL;
const [user, view, ...given] = process.argv.slice(2);
const names = given.filter(n => !n.startsWith('!'));
const others = given.filter(n => n.startsWith('!')).map(n => n.slice(1));
if (!url || !process.env.PASSWORD || !['owner', 'admin', 'nothing'].includes(view)) {
  console.error(
    'usage: CONSOLE_URL=... PASSWORD=... sign-in.mjs USER owner|admin|nothing [NAME...]'
  );
  process.exit(2);
}

if (process.env.CONSOLE_CA) {
  await new Promise((resolve, reject) =>
    https
      .get(url, { ca: readFileSync(process.env.CONSOLE_CA) }, r => resolve(r.resume()))
      .on('error', reject)
  );
}

const browser = await puppeteer.launch({
  executablePath: process.env.CHROME || '/usr/bin/google-chrome',
  args: ['--no-sandbox', '--lang=en', '--ignore-certificate-errors', '--no-proxy-server'],
  defaultViewport: { width: 1400, height: 1000 },
});
const page = await browser.newPage();

const text = () => page.evaluate(() => document.body.innerText.replace(/\s+/g, ' '));

async function until(what, found, seconds = 60) {
  for (let i = 0; i < seconds * 4; i++) {
    // A page on its way to another cannot be asked.
    const got = await found().catch(() => undefined);
    if (got) {
      return got;
    }
    await new Promise(r => setTimeout(r, 250));
  }
  throw new Error(`waited ${seconds} s for ${what}`);
}

const press = name =>
  page.evaluate(name => {
    const b = [...document.querySelectorAll('button')].find(b => b.textContent.trim() === name);
    b?.click();
    return !!b;
  }, name);

// The status with which the management cluster answers the browser's session.
const status = path => page.evaluate(async p => (await fetch(`/clusters/kurnik${p}`)).status, path);

function expect(what, got, want) {
  if (got !== want) {
    throw new Error(`${what}: ${got}, want ${want}`);
  }
}

const tenants = '/apis/kurnik.run/v1alpha1/tenants';
const one = name => `${tenants}?fieldSelector=metadata.name%3D${name}`;

try {
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  await until('the button Sign In', () => press('Sign In'));
  // The provider's form opens in a window of its own.
  const form = await until('the form of the identity provider', async () => {
    for (const p of await browser.pages()) {
      if (await p.$('input[type=password]').catch(() => null)) {
        return p;
      }
    }
  });
  await form.type('input[name=login]', user);
  await form.type('input[type=password]', process.env.PASSWORD);
  await form.keyboard.press('Enter');
  await until('the console after signing in', async () => !/\/login$/.test(page.url()));

  // Nobody reads Secrets or somebody else's rights through the console.
  await until('the session', async () => (await status('/version')) === 200);
  expect('the list of Secrets', await status('/api/v1/secrets'), 403);
  expect('the list of all tenants', await status(tenants), view === 'admin' ? 200 : 403);
  await page.goto(`${url}/c/kurnik/kurnik`, { waitUntil: 'domcontentloaded' });
  if (view === 'nothing') {
    await until('the words that the user owns no tenant', async () =>
      /no tenant/i.test(await text())
    );
  }
  for (const name of names) {
    expect(`tenant ${name}`, await status(one(name)), 200);
    await until(`tenant ${name} on the page`, async () => (await text()).includes(name));
  }
  const clusters = name => `/apis/cluster.x-k8s.io/v1beta2/namespaces/tenant-${name}/clusters`;
  for (const name of names) {
    expect(`the clusters of tenant ${name}`, await status(clusters(name)), 200);
  }
  for (const name of others) {
    expect(`tenant ${name}`, await status(one(name)), 403);
    expect(`the clusters of tenant ${name}`, await status(clusters(name)), 403);
    expect(`tenant ${name} on the page`, (await text()).includes(name), false);
  }
  expect(
    'the clusters of all tenants on the page',
    /All clusters/.test(await text()),
    view === 'admin'
  );

  // The token stays out of reach of the page's scripts.
  const cookies = (await browser.cookies()).filter(c => c.name.startsWith('headlamp-auth'));
  expect('a cookie with the token', cookies.length > 0, true);
  for (const c of cookies) {
    expect(
      `cookie ${c.name}: httpOnly, secure, sameSite`,
      `${c.httpOnly} ${c.secure} ${c.sameSite}`,
      'true true Strict'
    );
  }
  console.log(`${user}: signed in, sees what a user with the view "${view}" should`);
} catch (e) {
  console.error(
    `${user}: ${e.message}\nat ${page.url()} the page shows: ${await text().catch(() => '')}`
  );
  process.exitCode = 1;
} finally {
  if (process.env.SHOTS) {
    await page.screenshot({ path: `${process.env.SHOTS}/sign-in-${user}.png` }).catch(() => {});
  }
  await browser.close();
}
