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

import { Router, useTranslation, Utils } from '@kinvolk/headlamp-plugin/lib';
import { Loader } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Redirect } from 'react-router-dom';
import { useViewer } from '../api';
import { clusterLanding } from '../lib/whoami';

/** The route name of the console's home page. */
export const routeHome = 'kurnik';

/**
 * Headlamp's own cluster overview. Looked up when rendered, since the host
 * Headlamp sets its default routes after plugins load; guarded, since an
 * older host may not offer the lookup (tested with Headlamp 0.46).
 */
function headlampOverview() {
  return Router.getDefaultRoutes?.()?.cluster?.component ?? null;
}

/**
 * Takes Headlamp's cluster overview route ("/"): tenant owners are sent to
 * the console, everyone else sees Headlamp's overview (see clusterLanding).
 */
export function ClusterLanding() {
  const { t } = useTranslation();
  const { viewer, error } = useViewer();
  const several = (Utils.getClusterGroup?.() ?? []).length > 1;
  const landing = clusterLanding(viewer, error !== null, several);
  if (landing === 'wait') {
    return <Loader title={t('Reading your permissions')} />;
  }
  if (landing === 'console') {
    return <Redirect to={Router.createRouteURL(routeHome)} />;
  }
  const Overview = headlampOverview();
  return Overview ? <Overview /> : null;
}
