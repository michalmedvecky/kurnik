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

// Deleting a cluster deletes its volumes. The platform refuses that while a
// volume has the reclaim policy Retain, or while the cluster does not say
// whether one has, until the owner agrees with an annotation
// (internal/webhook/cluster_delete.go).

import { parseReason, ReasonedMessage } from './reasons';

export const annotationDeleteRetained = 'kurnik.run/allow-delete-with-retained-volumes';

/**
 * What would be lost, when the refusal is one the owner can agree to, else
 * null. Without the kubectl command: the dialog does what it says.
 */
export function volumesToLose(error: string | null | undefined): ReasonedMessage | null {
  const { reason, text } = parseReason(error);
  if (reason !== 'RetainedVolumes' && reason !== 'VolumesUnknown') {
    return null;
  }
  return { reason, text: text.replace(/ (Then agree to the loss|If it never will, or) .*$/s, '') };
}

/** Whether two answers say the same is lost. Why a cluster does not answer may differ. */
export function sameVolumes(a: ReasonedMessage | null, b: ReasonedMessage | null): boolean {
  return a?.reason === b?.reason && (a?.reason === 'VolumesUnknown' || a?.text === b?.text);
}
