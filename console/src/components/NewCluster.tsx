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

// The create-cluster form. It offers what the cluster classes declare
// (contract C5), sends the Cluster as a dry run on every change and shows
// what the platform answers (C6), shows the YAML, and creates it. It never
// computes quota itself (contract, rule 4).

import { Router, useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { Loader, SectionBox } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import {
  Alert,
  AlertTitle,
  Box,
  Button,
  Card,
  CardContent,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  Grid,
  IconButton,
  MenuItem,
  Radio,
  RadioGroup,
  Switch,
  TextField,
  ToggleButton,
  ToggleButtonGroup,
  Typography,
} from '@mui/material';
import { useEffect, useMemo, useState } from 'react';
import { useHistory, useParams } from 'react-router-dom';
import { stringify } from 'yaml';
import { AdmissionAnswer, createCluster } from '../api';
import {
  newestReleases,
  OfferedClass,
  offeredClasses,
  SizeSchema,
  sizeSchema,
  systemNamespace,
} from '../lib/classes';
import {
  buildCluster,
  ClusterForm,
  defaultSize,
  formProblems,
  parseReservation,
  PoolForm,
  Size,
} from '../lib/clusterSpec';
import { parseReason } from '../lib/reasons';
import { ClusterClass, Tenant } from '../resources/kubeObjects';
import { ClusterClassObject } from '../resources/types';
import { nodeOSText, ReasonAlert } from './common';
import { routeCluster } from './TenantOverview';

export const routeNewCluster = 'kurnik-new-cluster';

type T = (key: string, opts?: Record<string, unknown>) => string;

/** A number field's value; empty and partial input is NaN, caught by formProblems. */
const toNumber = (v: string) => (v.trim() === '' ? NaN : Number(v));

const fallbackCP: Size = { vcpus: 2, memoryGiB: 4, diskGiB: 40 };
const fallbackWorker: Size = { vcpus: 4, memoryGiB: 8, diskGiB: 60 };

function familyText(t: T, family: string): string {
  switch (family) {
    case 'standard':
      return t('Standard: control plane on its own machines');
    case 'standard-ha':
      return t('Highly available: control plane spread over Proxmox nodes');
    case 'hosted':
      return t('Hosted: control plane run by the platform');
    default:
      return family || t('Other');
  }
}

function SizeFields({
  value,
  schema,
  onChange,
  idPrefix,
}: {
  value: Size;
  schema: SizeSchema | null;
  onChange: (s: Size) => void;
  idPrefix: string;
}) {
  const { t } = useTranslation();
  const field = (key: keyof Size, label: string) => {
    const lim = schema?.[key];
    const v = value[key];
    const out =
      !Number.isInteger(v) ||
      (lim?.min !== undefined && v < lim.min) ||
      (lim?.max !== undefined && v > lim.max);
    return (
      <TextField
        id={`${idPrefix}-${key}`}
        type="number"
        size="small"
        label={label}
        value={Number.isNaN(v) ? '' : v}
        error={out}
        helperText={
          lim?.min !== undefined && lim?.max !== undefined
            ? t('{{min}} to {{max}}', { min: lim.min, max: lim.max })
            : undefined
        }
        inputProps={{ min: lim?.min, max: lim?.max }}
        onChange={e => onChange({ ...value, [key]: toNumber(e.target.value) })}
        sx={{ width: 140, mr: 2 }}
      />
    );
  };
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', mt: 1 }}>
      {field('vcpus', t('vCPUs'))}
      {field('memoryGiB', t('Memory (GiB)'))}
      {field('diskGiB', t('Disk (GiB)'))}
    </Box>
  );
}

function PoolCard({
  pool,
  index,
  workerClasses,
  schema,
  problems,
  onChange,
  onRemove,
}: {
  pool: PoolForm;
  index: number;
  workerClasses: string[];
  schema: SizeSchema | null;
  problems: Record<string, string>;
  onChange: (p: PoolForm) => void;
  onRemove?: () => void;
}) {
  const { t } = useTranslation();
  const nameProblem = problems[`pool${index}.name`];
  return (
    <Card variant="outlined" sx={{ mb: 2 }}>
      <CardContent>
        <Box sx={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 2 }}>
          <TextField
            size="small"
            label={t('Pool name')}
            value={pool.name}
            error={!!nameProblem}
            helperText={
              nameProblem === 'duplicate'
                ? t('Another pool has this name.')
                : nameProblem
                ? t('Lower-case letters, digits and dashes.')
                : undefined
            }
            onChange={e => onChange({ ...pool, name: e.target.value })}
          />
          {workerClasses.length > 1 && (
            <TextField
              select
              size="small"
              label={t('Worker class')}
              value={pool.workerClass}
              onChange={e => onChange({ ...pool, workerClass: e.target.value })}
              sx={{ minWidth: 160 }}
            >
              {workerClasses.map(c => (
                <MenuItem key={c} value={c}>
                  {c}
                </MenuItem>
              ))}
            </TextField>
          )}
          <FormControlLabel
            control={
              <Switch
                checked={pool.autoscale}
                onChange={e => onChange({ ...pool, autoscale: e.target.checked })}
              />
            }
            label={t('Autoscale')}
          />
          {pool.autoscale ? (
            <>
              <TextField
                size="small"
                type="number"
                label={t('Minimum nodes')}
                value={Number.isNaN(pool.min) ? '' : pool.min}
                error={!!problems[`pool${index}.range`]}
                onChange={e => onChange({ ...pool, min: toNumber(e.target.value) })}
                sx={{ width: 140 }}
              />
              <TextField
                size="small"
                type="number"
                label={t('Maximum nodes')}
                value={Number.isNaN(pool.max) ? '' : pool.max}
                error={!!problems[`pool${index}.range`]}
                helperText={
                  problems[`pool${index}.range`] === 'range'
                    ? t('The minimum is above the maximum.')
                    : problems[`pool${index}.range`]
                    ? t('Enter whole numbers.')
                    : undefined
                }
                onChange={e => onChange({ ...pool, max: toNumber(e.target.value) })}
                sx={{ width: 140 }}
              />
            </>
          ) : (
            <TextField
              size="small"
              type="number"
              label={t('Nodes')}
              value={Number.isNaN(pool.replicas) ? '' : pool.replicas}
              error={!!problems[`pool${index}.range`]}
              onChange={e => onChange({ ...pool, replicas: toNumber(e.target.value) })}
              sx={{ width: 140 }}
            />
          )}
          {onRemove && (
            <IconButton aria-label={t('Remove pool')} onClick={onRemove} size="small">
              ×
            </IconButton>
          )}
        </Box>
        <Typography variant="body2" sx={{ mt: 2 }}>
          {t('Size of each node')}
        </Typography>
        <SizeFields
          value={pool.size}
          schema={schema}
          onChange={size => onChange({ ...pool, size })}
          idPrefix={`pool${index}`}
        />
      </CardContent>
    </Card>
  );
}

/** Whether Create may be offered for this answer. */
export function admits(answer: AdmissionAnswer | null): boolean {
  return (
    !!answer &&
    !answer.error &&
    !answer.warnings.some(w => parseReason(w).reason === 'InvalidTopology')
  );
}

/** What the platform answered to the dry run. */
export function AdmissionPanel({
  answer,
  checking,
  formOk,
}: {
  answer: AdmissionAnswer | null;
  checking: boolean;
  formOk: boolean;
}) {
  const { t } = useTranslation();
  if (!formOk) {
    return <Alert severity="info">{t('Fill in the form to see what the platform says.')}</Alert>;
  }
  if (checking || !answer) {
    return (
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
        <CircularProgress size={18} />
        <Typography variant="body2">{t('Asking the platform')}</Typography>
      </Box>
    );
  }
  if (answer.error && answer.unreachable) {
    return (
      <Alert severity="warning">
        <AlertTitle>{t('The platform could not be asked')}</AlertTitle>
        {answer.error}
      </Alert>
    );
  }
  if (answer.error) {
    const m = parseReason(answer.error);
    return (
      <>
        <Typography variant="body2" sx={{ fontWeight: 500 }}>
          {t('The platform would refuse this cluster:')}
        </Typography>
        <ReasonAlert message={m} severity="error" />
      </>
    );
  }
  const reasoned = answer.warnings.map(parseReason);
  const reservation = reasoned
    .filter(w => w.reason === 'Reservation')
    .map(w => parseReservation(w.text))
    .find(r => r !== null);
  const waits = reasoned.some(w => w.reason === 'OverQuota');
  const invalid = reasoned.some(w => w.reason === 'InvalidTopology');
  return (
    <>
      {reasoned.map((w, i) => {
        if (w.reason === 'Reservation') {
          const r = parseReservation(w.text);
          if (r) {
            return (
              <Alert severity="info" key={i} sx={{ my: 1 }}>
                <AlertTitle>{t('Quota this cluster reserves')}</AlertTitle>
                {t(
                  'At its largest {{vcpus}} vCPUs, {{memoryGiB}} GiB of memory and {{diskGiB}} GiB of disk. The tenant has {{leftVcpus}} vCPUs, {{leftMemoryGiB}} GiB of memory and {{leftDiskGiB}} GiB of disk left.',
                  {
                    vcpus: r.reserves.vcpus,
                    memoryGiB: r.reserves.memoryGiB,
                    diskGiB: r.reserves.diskGiB,
                    leftVcpus: r.left.vcpus,
                    leftMemoryGiB: r.left.memoryGiB,
                    leftDiskGiB: r.left.diskGiB,
                  }
                )}
              </Alert>
            );
          }
        }
        const severity =
          w.reason === 'InvalidTopology' ? 'error' : w.reason === 'OverQuota' ? 'warning' : 'info';
        return <ReasonAlert key={i} message={w} severity={severity} />;
      })}
      {reservation && !waits && !invalid && (
        <Alert severity="success" sx={{ my: 1 }}>
          {t('The platform accepts this cluster and it fits the quota.')}
        </Alert>
      )}
      {!reservation && !waits && !invalid && (
        <Alert severity="info" sx={{ my: 1 }}>
          {t('The platform accepts this cluster. It said nothing about quota.')}
        </Alert>
      )}
    </>
  );
}

function initialPool(cc: ClusterClassObject | undefined, name: string): PoolForm {
  const offered = cc ? (cc.spec.workers?.machineDeployments ?? []).map(m => m.class) : [];
  return {
    name,
    workerClass: offered[0] ?? 'worker',
    autoscale: false,
    replicas: 2,
    min: 1,
    max: 3,
    size: defaultSize(cc ? sizeSchema(cc, 'workerSize') : null, fallbackWorker),
  };
}

export function NewClusterForm({
  namespace,
  classes,
  onCreated,
}: {
  namespace: string;
  classes: ClusterClassObject[];
  onCreated: (name: string) => void;
}) {
  const { t } = useTranslation();
  const offered: OfferedClass[] = useMemo(() => offeredClasses(classes), [classes]);
  const first = offered[0];
  const classOf = (name: string) => classes.find(c => c.metadata.name === name);
  const [form, setForm] = useState<ClusterForm>(() => {
    const cc = first ? classOf(first.name) : undefined;
    return {
      name: '',
      namespace,
      className: first?.name ?? '',
      version: first?.versions[0] ?? '',
      controlPlaneReplicas: 1,
      controlPlaneSize: defaultSize(cc ? sizeSchema(cc, 'controlPlaneSize') : null, fallbackCP),
      nodeOS: '',
      pools: [initialPool(cc, 'default')],
    };
  });
  const [allReleases, setAllReleases] = useState(false);
  const newest = newestReleases(offered);
  // The chosen one stays in the list also when a newer release appears.
  const listedClasses = allReleases
    ? offered
    : offered.filter(o => newest.includes(o) || o.name === form.className);
  const cc = classOf(form.className);
  const cpSchema = cc ? sizeSchema(cc, 'controlPlaneSize') : null;
  const workerSchema = cc ? sizeSchema(cc, 'workerSize') : null;
  const chosen = offered.find(o => o.name === form.className);
  const defaults = {
    controlPlaneSize: defaultSize(cpSchema, fallbackCP),
    workerSize: defaultSize(workerSchema, fallbackWorker),
  };
  const problems = formProblems(form);
  const formOk = Object.keys(problems).length === 0 && !!form.className && !!form.version;
  const obj = buildCluster(form, defaults);
  const key = JSON.stringify(obj);

  // The answer belongs to the object it was asked about: an answer for an
  // older form is never shown as the answer for this one.
  const [asked, setAsked] = useState<{ key: string; answer: AdmissionAnswer } | null>(null);
  const answer = asked?.key === key ? asked.answer : null;
  const checking = formOk && !answer;
  const [showYaml, setShowYaml] = useState(false);
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  useEffect(() => {
    if (!formOk) {
      return;
    }
    let live = true;
    const timer = setTimeout(() => {
      createCluster(JSON.parse(key), true).then(a => {
        if (live) {
          setAsked({ key, answer: a });
        }
      });
    }, 600);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [key, formOk]);

  const chooseClass = (name: string) => {
    const o = offered.find(x => x.name === name);
    const c = classOf(name);
    setForm(f => ({
      ...f,
      className: name,
      version: o?.versions.includes(f.version) ? f.version : o?.versions[0] ?? f.version,
      controlPlaneSize: defaultSize(c ? sizeSchema(c, 'controlPlaneSize') : null, fallbackCP),
      nodeOS: o?.nodeOS.includes(f.nodeOS) ? f.nodeOS : '',
      pools: f.pools.map(p => ({
        ...p,
        workerClass: o?.workerClasses.includes(p.workerClass)
          ? p.workerClass
          : o?.workerClasses[0] ?? p.workerClass,
        size: defaultSize(c ? sizeSchema(c, 'workerSize') : null, fallbackWorker),
      })),
    }));
  };

  const create = async () => {
    setCreating(true);
    setCreateError(null);
    const a = await createCluster(obj, false);
    setCreating(false);
    if (a.error) {
      setCreateError(a.error);
      return;
    }
    onCreated(form.name);
  };

  if (offered.length === 0) {
    return (
      <Alert severity="warning">
        {t('The platform offers no cluster class yet. Ask a platform administrator.')}
      </Alert>
    );
  }

  return (
    <Grid container spacing={3}>
      <Grid item xs={12} lg={8}>
        <TextField
          id="kurnik-cluster-name"
          label={t('Cluster name')}
          value={form.name}
          onChange={e => setForm({ ...form, name: e.target.value.trim() })}
          error={!!form.name && !!problems.name}
          helperText={t(
            'Lower-case letters, digits and dashes, for example "shop" or "team-a-dev".'
          )}
          fullWidth
          sx={{ mb: 3 }}
        />

        <Typography variant="h6">{t('Kind of cluster')}</Typography>
        <RadioGroup
          value={form.className}
          onChange={e => chooseClass(e.target.value)}
          sx={{ mb: 1 }}
        >
          {listedClasses.map(o => (
            <FormControlLabel
              key={o.name}
              value={o.name}
              control={<Radio />}
              label={
                <span>
                  {familyText(t, o.family)}{' '}
                  <Typography component="span" variant="caption" color="text.secondary">
                    {o.release
                      ? t('{{name}}, release {{release}}', { name: o.name, release: o.release })
                      : o.name}
                  </Typography>
                </span>
              }
            />
          ))}
        </RadioGroup>
        {newest.length < offered.length && (
          <FormControlLabel
            sx={{ mb: 2, display: 'block' }}
            control={
              <Switch
                size="small"
                checked={allReleases}
                onChange={e => {
                  setAllReleases(e.target.checked);
                  // A release that is no longer listed cannot stay chosen.
                  if (!e.target.checked && !newest.some(o => o.name === form.className)) {
                    const same = newest.find(o => o.family === chosen?.family) ?? newest[0];
                    chooseClass(same.name);
                  }
                }}
              />
            }
            label={t('Show older releases')}
          />
        )}

        {chosen && chosen.versions.length > 0 ? (
          <TextField
            select
            label={t('Kubernetes version')}
            value={form.version}
            onChange={e => setForm({ ...form, version: e.target.value })}
            sx={{ minWidth: 240, mb: 3 }}
          >
            {chosen.versions.map((v, i) => (
              <MenuItem key={v} value={v}>
                {i === 0 ? t('{{version}} (recommended)', { version: v }) : v}
              </MenuItem>
            ))}
          </TextField>
        ) : (
          <TextField
            label={t('Kubernetes version')}
            value={form.version}
            placeholder="v1.36.7"
            onChange={e => setForm({ ...form, version: e.target.value.trim() })}
            sx={{ minWidth: 240, mb: 3 }}
          />
        )}

        <Typography variant="h6">{t('Control plane')}</Typography>
        {chosen?.hosted ? (
          <Alert severity="info" sx={{ my: 1 }}>
            {t(
              'The platform runs the control plane on the management host, so it needs no nodes of yours and has no size to choose. While the management host is off, the API of this cluster does not answer; your applications keep running, but their LoadBalancer addresses can go silent.'
            )}
          </Alert>
        ) : (
          <>
            <ToggleButtonGroup
              exclusive
              value={form.controlPlaneReplicas}
              onChange={(_, v) => v && setForm({ ...form, controlPlaneReplicas: v })}
              sx={{ my: 1 }}
            >
              <ToggleButton value={1}>{t('1 node, for development')}</ToggleButton>
              <ToggleButton value={3}>{t('3 nodes, survives the loss of one')}</ToggleButton>
            </ToggleButtonGroup>
            <SizeFields
              value={form.controlPlaneSize}
              schema={cpSchema}
              onChange={controlPlaneSize => setForm({ ...form, controlPlaneSize })}
              idPrefix="cp"
            />
          </>
        )}

        {chosen && chosen.nodeOS.length > 1 && (
          <TextField
            select
            label={t('Operating system of the nodes')}
            value={form.nodeOS || chosen.nodeOS[0]}
            onChange={e =>
              setForm({
                ...form,
                nodeOS: e.target.value === chosen.nodeOS[0] ? '' : e.target.value,
              })
            }
            helperText={t(
              'Choose it now: changing it later is not tested. The platform needs a node image of this system for the Kubernetes version.'
            )}
            fullWidth
            sx={{ mt: 3 }}
          >
            {chosen.nodeOS.map(os => (
              <MenuItem key={os} value={os}>
                {nodeOSText(os)}
              </MenuItem>
            ))}
          </TextField>
        )}

        <Typography variant="h6" sx={{ mt: 3 }}>
          {t('Node pools')}
        </Typography>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
          {t(
            'Workers run your applications. An autoscaled pool grows and shrinks between its minimum and maximum.'
          )}
        </Typography>
        {form.pools.length > 0 && form.pools.every(p => p.autoscale) && (
          <Alert severity="info" sx={{ mb: 2 }}>
            {t(
              "Keep one pool with a fixed number of nodes: the cluster's own add-ons need a worker and would hold a node of an autoscaled pool."
            )}
          </Alert>
        )}
        {form.pools.map((p, i) => (
          <PoolCard
            key={i}
            pool={p}
            index={i}
            workerClasses={chosen?.workerClasses ?? []}
            schema={workerSchema}
            problems={problems}
            onChange={np =>
              setForm({ ...form, pools: form.pools.map((x, j) => (j === i ? np : x)) })
            }
            onRemove={
              form.pools.length > 1
                ? () => setForm({ ...form, pools: form.pools.filter((_, j) => j !== i) })
                : undefined
            }
          />
        ))}
        <Button
          onClick={() =>
            setForm({
              ...form,
              pools: [...form.pools, initialPool(cc, `pool-${form.pools.length + 1}`)],
            })
          }
        >
          {t('Add a node pool')}
        </Button>
      </Grid>

      <Grid item xs={12} lg={4}>
        <Box sx={{ position: { lg: 'sticky' }, top: 16 }}>
          <Typography variant="h6">{t('What the platform says')}</Typography>
          <AdmissionPanel answer={answer} checking={checking} formOk={formOk} />
          {createError && <ReasonAlert message={parseReason(createError)} severity="error" />}
          <Box sx={{ display: 'flex', gap: 2, mt: 2 }}>
            <Button variant="outlined" onClick={() => setShowYaml(true)} disabled={!formOk}>
              {t('Show YAML')}
            </Button>
            <Button
              variant="contained"
              onClick={() => setShowYaml(true)}
              disabled={!formOk || creating || !admits(answer)}
            >
              {creating
                ? t('Creating')
                : answer?.warnings.some(w => parseReason(w).reason === 'OverQuota')
                ? t('Create, it waits for quota')
                : t('Create cluster')}
            </Button>
          </Box>
        </Box>
      </Grid>

      <Dialog open={showYaml} onClose={() => setShowYaml(false)} maxWidth="md" fullWidth>
        <DialogTitle>{t('The cluster as YAML')}</DialogTitle>
        <DialogContent>
          <Typography variant="body2" sx={{ mb: 1 }}>
            {t(
              'This is the whole object the console sends. The same file works with kubectl apply or in a GitOps repository.'
            )}
          </Typography>
          <Box
            component="pre"
            sx={{ fontFamily: 'monospace', fontSize: 13, whiteSpace: 'pre', overflow: 'auto' }}
          >
            {stringify(obj)}
          </Box>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => navigator.clipboard?.writeText(stringify(obj))}>
            {t('Copy')}
          </Button>
          <Button onClick={() => setShowYaml(false)}>{t('Close')}</Button>
          <Button
            variant="contained"
            onClick={() => {
              setShowYaml(false);
              create();
            }}
            disabled={!formOk || creating || !admits(answer)}
          >
            {t('Create cluster')}
          </Button>
        </DialogActions>
      </Dialog>
    </Grid>
  );
}

export function NewCluster() {
  const { t } = useTranslation();
  const { tenant: tenantName } = useParams<{ tenant: string }>();
  const history = useHistory();
  const [tenants, tenantError] = Tenant.useList({ fieldSelector: `metadata.name=${tenantName}` });
  const [classes, classError] = ClusterClass.useList({ namespace: systemNamespace });
  const namespace = tenants?.[0]?.jsonData.status?.namespace;
  if (tenantError || classError) {
    return (
      <SectionBox title={t('New cluster')}>
        <Alert severity="error">
          {tenantError
            ? t('Could not read tenant {{name}}.', { name: tenantName })
            : t('Could not read the cluster classes.')}
        </Alert>
      </SectionBox>
    );
  }
  if (!tenants || !classes) {
    return <Loader title={t('Reading the cluster classes')} />;
  }
  if (!namespace) {
    return (
      <SectionBox title={t('New cluster')}>
        <Alert severity="info">
          {t('The tenant is being set up: it has no namespace for clusters yet.')}
        </Alert>
      </SectionBox>
    );
  }
  return (
    <SectionBox title={t('New cluster in tenant {{name}}', { name: tenantName })}>
      <NewClusterForm
        namespace={namespace}
        classes={classes.map(c => c.jsonData)}
        onCreated={name => history.push(Router.createRouteURL(routeCluster, { namespace, name }))}
      />
    </SectionBox>
  );
}
