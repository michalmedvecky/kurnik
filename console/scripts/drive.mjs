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

// Works a cluster's page as a person does: opens it in Chrome, presses the
// buttons, and follows on the page what comes of it. For the end-to-end suite
// (test/lab) and for trying a change against any API server.
//
//   CONSOLE_URL=... node scripts/drive.mjs CONTEXT NAMESPACE CLUSTER ACTION
//
// CONSOLE_URL is what `kurnik console` prints, without the last slash. It is not
// an argument, because every user of the machine sees those. CONTEXT is the
// kubeconfig context to work as. ACTION is one of
//   schedule HOURS KEEP   changes the backup schedule
//   upgrade VERSION       upgrades Kubernetes and follows until all nodes are done
//   move CLASS            moves to the class and follows until the move is over
//   restore SNAPSHOT      restores from the backup and follows until it is over
//   delete DISK           deletes the cluster, agreeing to lose the volume to be kept
//                         that the dialog has to name
//   alert NAME            changes nothing: waits until the page lists the alert
//   load                  the same for the load of the nodes, processors and memory
//
//   receiver NAME ADDRESSES
//                         on the tenant's page: sends alerts by e-mail there, and
//                         waits until the page says so. CLUSTER does not matter
//   test-receiver NAME    sends a test alert there and waits until it is handed over
//
// It prints "started" once the platform has taken the change (alert, load:
// once the page shows it), then each new text of the progress. Exit status 1: something
// was not as it should be; what the page showed is printed. CHROME names the
// browser, SHOTS a directory for screenshots, FOLLOW_MINUTES how long to follow
// (60).
import puppeteer from 'puppeteer-core';

const url = process.env.CONSOLE_URL;
const [context, namespace, cluster, action, ...args] = process.argv.slice(2);
const actions = {
  schedule: {
    open: 'Change the schedule',
    fill: async () => {
      await type('#kurnik-backup-hours', args[0]);
      await type('#kurnik-backup-keep', args[1]);
    },
    submit: 'Save the schedule',
  },
  upgrade: {
    open: 'Upgrade Kubernetes',
    fill: () => choose('#kurnik-upgrade-version', args[0]),
    submit: 'Upgrade the cluster',
    progress: `Upgrade to Kubernetes ${args[0]}`,
  },
  move: {
    open: 'Move to a newer class',
    fill: () => choose('#kurnik-move-target', args[0]),
    submit: 'Move the cluster',
    progress: `Move to class ${args[0]}`,
  },
  restore: {
    open: 'Restore',
    row: args[0],
    // The field appears with the platform's answer.
    fill: () => type('#kurnik-restore-confirm', cluster),
    submit: 'Restore the cluster',
    progress: 'Restore from backup',
  },
  delete: {
    open: 'Delete cluster',
    fill: async () => {
      await until(
        `the dialog to name ${args[0]}`,
        disk => document.querySelector('[role=dialog]')?.textContent.includes(disk),
        [args[0]]
      );
      await type('#kurnik-delete-confirm', cluster);
      const allowed = await page.evaluate(() =>
        [...document.querySelectorAll('[role=dialog] button')].some(
          b => b.textContent.trim() === 'Delete cluster' && !b.disabled
        )
      );
      if (allowed) {
        throw new Error('the deletion was allowed before the loss was agreed to');
      }
      await page.evaluate(() => document.querySelector('[role=dialog] input[type=checkbox]').click());
    },
    submit: 'Delete cluster',
  },
  // An alert's rule runs once a minute, on metrics that come as often.
  alert: { shows: ['Alerts', text => text.includes(args[0])], minutes: 10 },
  // In steps of five minutes.
  load: {
    shows: [
      'Load',
      text => ['Processors', 'Memory'].every(of => text.includes(`${of} of all nodes Latest `)),
    ],
    minutes: 15,
    args: 0,
  },
  receiver: {
    tenant: true,
    args: 2,
    open: 'Add a destination',
    fill: async () => {
      await type('#kurnik-receiver-name', args[0]);
      await type('#kurnik-receiver-to', args[1]);
    },
    submit: 'Send alerts there',
    says: 'Alerts are sent here',
  },
  'test-receiver': { tenant: true, press: 'Send a test', says: 'Handed over' },
};
const act = actions[action];
if (!url || !act || args.length < (act.args ?? 1) || (action === 'schedule' && !args[1])) {
  console.error(
    'usage: CONSOLE_URL=... drive.mjs CONTEXT NAMESPACE CLUSTER schedule|upgrade|move|restore|delete|alert|load|receiver|test-receiver ...'
  );
  process.exit(2);
}

const browser = await puppeteer.launch({
  executablePath: process.env.CHROME || '/usr/bin/google-chrome',
  args: ['--no-sandbox', '--lang=en'],
  defaultViewport: { width: 1400, height: 1800 },
});
const page = await browser.newPage();
const pageErrors = [];
page.on('pageerror', e => pageErrors.push(e.message));

const shot = async name =>
  process.env.SHOTS &&
  page.screenshot({ path: `${process.env.SHOTS}/${[action, ...args, name].join('-')}.png` });

/** Waits until fn, run in the page, returns something true, and returns that. */
async function until(what, fn, params = [], seconds = 60) {
  try {
    const handle = await page.waitForFunction(
      fn,
      { timeout: seconds * 1000, polling: 500 },
      ...params
    );
    return await handle.jsonValue();
  } catch (err) {
    throw new Error(`waited ${seconds} s for ${what}: ${err.message}`);
  }
}

/** Presses an enabled button; in the table's row with a cell that is `row`, when given. */
const press = (label, scope = 'body', row = '') =>
  until(
    `the button "${label}"`,
    (label, scope, row) => {
      const all = [...document.querySelectorAll(`${scope} button`)];
      const button = all.find(
        b =>
          b.textContent.trim() === label &&
          !b.disabled &&
          (!row || [...(b.closest('tr')?.cells ?? [])].some(c => c.textContent.trim() === row))
      );
      button?.click();
      return !!button;
    },
    [label, scope, row]
  );

async function type(selector, text) {
  await page.waitForSelector(selector, { timeout: 60_000 });
  await page.focus(selector);
  await page.keyboard.down('Control');
  await page.keyboard.press('a');
  await page.keyboard.up('Control');
  await page.keyboard.type(text);
}

/** Picks a value of a MUI select, which is a list that opens. */
async function choose(selector, value) {
  await page.waitForSelector(selector, { timeout: 60_000 });
  await page.click(selector);
  await until(
    `the choice "${value}"`,
    value => {
      const option = [...document.querySelectorAll('[role=option]')].find(
        o => o.textContent.trim() === value
      );
      option?.click();
      return !!option;
    },
    [value]
  );
  await until('the list to close', () => !document.querySelector('[role=option]'));
}

/** Waits until the row of the table that has this name says one of these, and returns it. */
async function rowSays(name, ...wanted) {
  return until(
    `${name} to say "${wanted.join('" or "')}"`,
    (name, wanted) =>
      [...document.querySelectorAll('tr')].find(
        r => r.cells[0]?.textContent.trim() === name && wanted.some(w => r.textContent.includes(w))
      )?.innerText,
    [name, wanted],
    240
  );
}

/** The text of the section with this title; '' when the page has none. */
const section = title =>
  page.evaluate(title => {
    const heading = [...document.querySelectorAll('h1,h2,h3')].find(h =>
      h.textContent.trim().startsWith(title)
    );
    let box = heading;
    // Up to the box that holds more than the heading.
    while (box && box.innerText.trim() === heading.innerText.trim()) {
      box = box.parentElement;
    }
    return box?.innerText.replace(/\s+/g, ' ').trim() ?? '';
  }, title);

/** The cluster's state as the page tells it; '' when the page shows no cluster. */
const state = () =>
  page.evaluate(cluster => {
    const heading = [...document.querySelectorAll('h1,h2,h3')].some(
      h => h.textContent.trim() === cluster
    );
    const row = [...document.querySelectorAll('dt')].find(e => e.textContent.trim() === 'State');
    return (heading && row?.nextElementSibling?.textContent.trim()) || '';
  }, cluster);

async function follow(title) {
  const end = Date.now() + Number(process.env.FOLLOW_MINUTES || 60) * 60_000;
  let last = '';
  let gone = 0;
  for (let n = 0; ; ) {
    const text = await section(title);
    if (text && text !== last) {
      console.log(`${new Date().toISOString().slice(11, 19)} ${text}`);
      await shot(`progress-${n++}`);
      last = text;
    }
    // Away for a moment is not over, and away with the whole cluster is not
    // either: then the page does not work.
    const now = await state();
    gone = text ? 0 : now || !last ? gone + 1 : gone;
    // Ready, or on another move, to which this one was sent on.
    if (last && gone >= 15 && ['Ready', 'Moving to a newer class'].includes(now)) {
      console.log(`the page says: ${now}`);
      return;
    }
    if (!last && gone >= 60) {
      throw new Error(`the page never showed "${title}"`);
    }
    if (Date.now() > end) {
      throw new Error(`not over; the cluster is "${now}", the last of "${title}" was: ${last}`);
    }
    await new Promise(r => setTimeout(r, 2000));
  }
}

/** Makes the change in its dialog. */
async function change() {
  await press(act.open, 'body', act.row);
  await page.waitForSelector('[role=dialog]', { timeout: 60_000 });
  await act.fill();
  // The button waits for the platform's answer to a dry run.
  await until(
    `"${act.submit}" to be allowed`,
    label =>
      [...document.querySelectorAll('[role=dialog] button')].some(
        b => b.textContent.trim() === label && !b.disabled
      ),
    [act.submit]
  );
  await shot('dialog');
  await press(act.submit, '[role=dialog]');
  await until('the dialog to close', () => !document.querySelector('[role=dialog]'));
}

/**
 * Waits until the section with this title shows it. Headlamp may load the
 * page again, which ends what runs in it: then the next look counts.
 */
async function showsUp(title, shown, minutes) {
  const end = Date.now() + minutes * 60_000;
  for (let last = ''; ; await new Promise(r => setTimeout(r, 2000))) {
    last = await section(title).catch(err => `(${err.message})`);
    if (shown(last)) {
      return;
    }
    if (Date.now() > end) {
      throw new Error(`waited ${minutes} minutes for ${[action, ...args].join(' ')}; "${title}" says: ${last}`);
    }
  }
}

let failed = false;
try {
  const path = act.tenant ? `tenants/${namespace.replace(/^tenant-/, '')}` : `clusters/${namespace}/${cluster}`;
  await page.goto(`${url}/c/${context}/kurnik/${path}`, { waitUntil: 'domcontentloaded' });
  if (act.shows) {
    await showsUp(...act.shows, act.minutes);
  } else if (act.tenant) {
    if (act.press) {
      await press(act.press, 'body', args[0]);
      // The result of an earlier test is not the one of this.
      await rowSays(args[0], 'Being sent', 'Waiting');
    } else {
      await change();
    }
    const said = await rowSays(args[0], act.says, 'Not delivered', 'Not sent');
    if (!said.includes(act.says)) {
      throw new Error(`${args[0]} says: ${said}`);
    }
  } else {
    await change();
  }
  console.log('started');
  if (act.progress) {
    await follow(act.progress);
  }
  await shot('done');
  if (pageErrors.length) {
    throw new Error(`errors in the page: ${pageErrors.join('; ')}`);
  }
} catch (err) {
  failed = true;
  console.error(err.message);
  await shot('failed').catch(() => {});
  console.error(await page.evaluate(() => document.body.innerText).catch(() => ''));
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
