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

// The kurnik web console, a Headlamp plugin (decision 0024). It is a client
// of the management cluster's API and nothing else (console contract,
// section 1).

import { registerRoute, registerSidebarEntry } from '@kinvolk/headlamp-plugin/lib';
import { routeTenant } from './components/Admin';
import { ClusterDetail } from './components/ClusterDetail';
import { Home } from './components/Home';
import { ClusterLanding, routeHome } from './components/Landing';
import { NewCluster, routeNewCluster } from './components/NewCluster';
import { routeCluster, TenantPage } from './components/TenantOverview';

registerSidebarEntry({
  parent: null,
  name: 'kurnik',
  label: 'kurnik',
  url: '/kurnik',
  icon: 'mdi:server-network',
});

registerRoute({
  path: '/kurnik',
  sidebar: 'kurnik',
  name: routeHome,
  exact: true,
  component: () => <Home />,
});

registerRoute({
  path: '/kurnik/clusters/:namespace/:name',
  sidebar: 'kurnik',
  name: routeCluster,
  exact: true,
  component: () => <ClusterDetail />,
});

registerRoute({
  path: '/kurnik/tenants/:tenant/new-cluster',
  sidebar: 'kurnik',
  name: routeNewCluster,
  exact: true,
  component: () => <NewCluster />,
});

registerRoute({
  path: '/kurnik/tenants/:tenant',
  sidebar: 'kurnik',
  name: routeTenant,
  exact: true,
  component: () => <TenantPage />,
});

// Headlamp's cluster overview ("/") shows nodes and events of every
// namespace, which a tenant owner cannot read. Plugin routes are matched
// before Headlamp's own, so this route takes "/" and sends owners to the
// console; everyone else gets Headlamp's overview unchanged. Routes are
// kept by path, so another plugin that registers "/" replaces this one (or
// is replaced by it), whichever loads last.
registerRoute({
  path: '/',
  sidebar: 'cluster',
  name: 'Cluster',
  exact: true,
  component: () => <ClusterLanding />,
});
