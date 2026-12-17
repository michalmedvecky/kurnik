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

import { Router, useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { Loader } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Redirect } from 'react-router-dom';
import { useViewer } from '../api';
import { landsOnConsole } from '../lib/whoami';

/** The route name of the console's home page. */
export const routeHome = 'kurnik';

/**
 * Replaces the component of Headlamp's cluster overview route ("/"). Tenant
 * owners are sent to the console; everyone else sees Headlamp's own overview.
 */
export function ClusterLanding() {
  const { t } = useTranslation();
  const { viewer, error } = useViewer();
  if (!viewer && !error) {
    return <Loader title={t('Reading your permissions')} />;
  }
  if (landsOnConsole(viewer)) {
    return <Redirect to={Router.createRouteURL(routeHome)} />;
  }
  const Overview = Router.getDefaultRoutes().cluster?.component;
  if (!Overview) {
    return <Redirect to={Router.createRouteURL(routeHome)} />;
  }
  return <Overview />;
}
