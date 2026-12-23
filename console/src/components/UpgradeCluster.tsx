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

// Upgrading a cluster to a newer Kubernetes version: the dialog that starts it
// and the progress afterwards (docs/upgrade-kubernetes.md).

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { SectionBox } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import {
  Alert,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  LinearProgress,
  MenuItem,
  TextField,
  Typography,
} from '@mui/material';
import { useEffect, useState } from 'react';
import { setClusterVersion } from '../api';
import { annotationClassMove } from '../lib/classMove';
import { controlPlaneNodes } from '../lib/clusterState';
import { annotationRestoreState } from '../lib/etcdRestore';
import { Upgrade } from '../lib/upgrade';
import { ClusterObject } from '../resources/types';
import { ChangeAnswer, useChange } from './dryRun';

export function UpgradeClusterDialog({
  cluster,
  versions,
  onClose,
}: {
  cluster: ClusterObject;
  /** The versions the cluster can go to, the class's recommended one first. */
  versions: string[];
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name, namespace = '', annotations } = cluster.metadata;
  const [chosen, setChosen] = useState(versions[0]);
  // A version that is not on offer any more is chosen anew by the user: there
  // is no way back from another one.
  const version = versions.includes(chosen) ? chosen : '';
  const topo = cluster.spec.topology;
  const question = version
    ? JSON.stringify([
        namespace,
        name,
        version,
        topo?.version,
        topo?.classRef.name,
        annotations?.[annotationClassMove],
        annotations?.[annotationRestoreState],
      ])
    : null;
  const change = useChange(
    question,
    dryRun => setClusterVersion(namespace, name, version, dryRun),
    onClose
  );
  const nodes = controlPlaneNodes(cluster);

  useEffect(() => {
    if (!versions.length) {
      onClose(); // someone else has upgraded the cluster
    }
    // onClose is another function in each render of the page.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [versions.length]);
  if (!versions.length) {
    return null;
  }
  return (
    <Dialog open onClose={change.busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Upgrade Kubernetes of cluster {{name}}', { name })}</DialogTitle>
      <DialogContent>
        <TextField
          select
          id="kurnik-upgrade-version"
          label={t('New version')}
          helperText={t('The cluster runs {{version}}.', { version: topo?.version })}
          value={version}
          onChange={e => setChosen(e.target.value)}
          disabled={change.busy}
          fullWidth
          sx={{ mt: 1, mb: 2 }}
        >
          {versions.map(v => (
            <MenuItem key={v} value={v}>
              {v}
            </MenuItem>
          ))}
        </TextField>
        <Typography paragraph>
          {nodes === null
            ? t(
                'The platform upgrades the control plane first, then every worker is replaced by one of the new version. The address, volumes and applications stay.'
              )
            : t(
                'Every node is replaced by one of the new version: the control plane first, then the workers. The address, certificates, volumes and applications stay.'
              )}
        </Typography>
        <Alert severity="warning" sx={{ mb: 2 }}>
          {t(
            'There is no way back to the older version, and the upgrade cannot be cancelled. Applications with a single replica stop while their pod goes to a new node.'
          )}{' '}
          {nodes === 1 &&
            t(
              'This cluster has one control-plane node, so its API does not answer while that node is replaced.'
            )}
        </Alert>
        {nodes !== null && (
          <Typography paragraph variant="body2" color="text.secondary">
            {t(
              'Where backups are on, one is taken when the upgrade begins, but the upgrade does not wait for it. Look for a recent one first.'
            )}
          </Typography>
        )}
        <Typography paragraph variant="body2" color="text.secondary">
          {t(
            'The platform needs a node image of the new version, which its administrator imports. Without one the upgrade waits. Ask if you are not sure.'
          )}
        </Typography>
        {version && (
          <ChangeAnswer
            change={change}
            accepted={t('The platform accepts this upgrade.')}
            refused={t('The cluster cannot be upgraded now')}
          />
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={change.busy}>
          {t('Cancel')}
        </Button>
        <Button
          variant="contained"
          onClick={change.start}
          disabled={!change.accepted || change.busy}
        >
          {t('Upgrade the cluster')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/** Shown on the cluster's page while nodes of another version are left. */
export function UpgradeSection({ upgrade }: { upgrade: Upgrade }) {
  const { t } = useTranslation();
  return (
    <SectionBox title={t('Upgrade to Kubernetes {{version}}', { version: upgrade.to })}>
      <LinearProgress sx={{ mb: 2 }} />
      <Typography paragraph>
        {t('Nodes that run the new version: {{done}}. Older nodes left: {{old}}.', {
          done: upgrade.done,
          old: upgrade.old,
        })}
      </Typography>
      {upgrade.message && (
        <Alert severity="info" sx={{ whiteSpace: 'pre-wrap', mb: 1 }}>
          {upgrade.message}
        </Alert>
      )}
      <Typography variant="body2" color="text.secondary">
        {t(
          'If a new node keeps starting for more than a quarter of an hour, ask the administrator whether the platform has a node image of this version.'
        )}
      </Typography>
    </SectionBox>
  );
}
