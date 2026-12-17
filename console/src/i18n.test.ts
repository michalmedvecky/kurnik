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

import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

// English is the source catalogue (console contract, section 6). Every other
// catalogue translates every string of it.

const dir = join(process.cwd(), 'locales');
const load = (locale: string): Record<string, string> =>
  JSON.parse(readFileSync(join(dir, locale, 'translation.json'), 'utf8'));
const en = load('en');

describe('message catalogues', () => {
  for (const locale of readdirSync(dir).filter(l => l !== 'en')) {
    it(`${locale} translates every English string`, () => {
      const other = load(locale);
      const missing = Object.keys(en).filter(k => !other[k]);
      expect(missing).toEqual([]);
      expect(Object.keys(other).filter(k => !(k in en))).toEqual([]);
    });
  }
});
