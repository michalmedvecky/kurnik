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
import { Alert, List, ListItem, Typography } from '@mui/material';
import { useViewer } from '../api';
import { Viewer } from '../lib/whoami';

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
    <SectionBox title={t('kurnik')}>
      {viewer.admin && (
        <Typography>{t('You are a platform administrator: you see every tenant.')}</Typography>
      )}
      {viewer.tenants.length > 0 && (
        <>
          <Typography>{t('Tenants you own:')}</Typography>
          <List dense>
            {viewer.tenants.map(name => (
              <ListItem key={name}>{name}</ListItem>
            ))}
          </List>
        </>
      )}
    </SectionBox>
  );
}

export function Home() {
  const { viewer, error } = useViewer();
  return <HomeView viewer={viewer} error={error} />;
}
