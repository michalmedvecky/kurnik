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

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { Loader, SectionBox } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Alert, MenuItem, TextField, Typography } from '@mui/material';
import { useState } from 'react';
import { useViewer } from '../api';
import { Viewer } from '../lib/whoami';
import { CapiCluster } from '../resources/kubeObjects';
import { ClusterTable, TenantOverview } from './TenantOverview';

export function HomeView({ viewer, error }: { viewer: Viewer | null; error: string | null }) {
  const { t } = useTranslation();
  if (error) {
    return (
      <SectionBox title={t('kurnik')}>
        <Alert severity="error">{t('Could not read your permissions: {{error}}', { error })}</Alert>
      </SectionBox>
    );
  }
  if (!viewer) {
    return <Loader title={t('Reading your permissions')} />;
  }
  if (!viewer.admin && viewer.tenants.length === 0) {
    return (
      <SectionBox title={t('kurnik')}>
        <Alert severity={viewer.incomplete ? 'warning' : 'info'}>
          {viewer.incomplete
            ? t(
                'The API server did not list all your permissions, so the console cannot tell which tenants you own. Ask a platform administrator.'
              )
            : t(
                'Your account owns no tenant. Ask a platform administrator to add you or your group to the owners of a tenant.'
              )}
        </Alert>
      </SectionBox>
    );
  }
  return (
    <>
      {viewer.tenants.length > 0 && <OwnerHome tenants={viewer.tenants} />}
      {viewer.admin && <AdminHome />}
    </>
  );
}

function OwnerHome({ tenants }: { tenants: string[] }) {
  const { t } = useTranslation();
  const [tenant, setTenant] = useState(tenants[0]);
  return (
    <>
      {tenants.length > 1 && (
        <TextField
          select
          size="small"
          label={t('Tenant')}
          value={tenant}
          onChange={e => setTenant(e.target.value)}
          sx={{ m: 2, minWidth: 240 }}
        >
          {tenants.map(name => (
            <MenuItem key={name} value={name}>
              {name}
            </MenuItem>
          ))}
        </TextField>
      )}
      <TenantOverview key={tenant} name={tenant} />
    </>
  );
}

function AdminHome() {
  const { t } = useTranslation();
  const [clusters, error] = CapiCluster.useList();
  return (
    <SectionBox title={t('All clusters')}>
      <Typography sx={{ mb: 1 }}>
        {t('You are a platform administrator: you see every tenant.')}
      </Typography>
      <ClusterTable
        clusters={clusters?.map(c => c.jsonData) ?? null}
        error={error ? t('Could not read the clusters.') : null}
        showNamespace
      />
    </SectionBox>
  );
}

export function Home() {
  const { viewer, error } = useViewer();
  return <HomeView viewer={viewer} error={error} />;
}
