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

// How loaded a cluster is: processors and memory of its nodes over the last
// day, and its fullest volumes. From managed monitoring.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { SectionBox, SimpleTable } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Alert, Box, Grid, LinearProgress, Paper, Typography, useTheme } from '@mui/material';
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import { Monitored, useLoad, useVolumes } from '../api';
import { loadHours, LoadPoint, loadSummary, percent, VolumeUse } from '../lib/load';
import { ClusterObject } from '../resources/types';

const hour = 3600_000;

/** Whole hours, every sixth of the day, in the user's own time. */
function ticks(from: number, to: number): number[] {
  const out: number[] = [];
  const t = new Date(from);
  t.setMinutes(0, 0, 0);
  for (let at = t.getTime(); at <= to; at += hour) {
    if (at >= from && new Date(at).getHours() % 6 === 0) {
      out.push(at);
    }
  }
  return out;
}

const clock = (at: number) =>
  new Date(at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });

function PointTooltip({ active, payload }: { active?: boolean; payload?: any[] }) {
  const point: LoadPoint | undefined = payload?.[0]?.payload;
  if (!active || !point || point.used === null) {
    return null;
  }
  return (
    <Paper elevation={3} sx={{ px: 1, py: 0.5 }}>
      <Typography variant="body2" sx={{ fontWeight: 600 }}>
        {percent(point.used)}
      </Typography>
      <Typography variant="caption" color="text.secondary">
        {new Date(point.time).toLocaleString()}
      </Typography>
    </Paper>
  );
}

/** One load over the last day. Its title says the latest and the highest value. */
export function LoadChart({ title, state }: { title: string; state: Monitored<LoadPoint[]> }) {
  const { t } = useTranslation();
  const theme = useTheme();
  const points = state.value;
  const now = Date.now();
  const summary = points && loadSummary(points, now);
  const ink = theme.palette.text.secondary;
  const values = summary && {
    latest: percent(summary.latest),
    highest: percent(summary.highest),
    time: new Date(summary.at).toLocaleString(),
  };
  const line = theme.palette.mode === 'dark' ? '#338ced' : '#257de0';
  const axis = { fill: ink, fontSize: 12 };
  const first = now - loadHours * hour;
  return (
    <Box>
      <Typography variant="body2" sx={{ fontWeight: 500 }}>
        {title}
      </Typography>
      <Typography variant="caption" color="text.secondary">
        {values && state.error
          ? t('{{latest}} at {{time}}; could not read it since: {{error}}', {
              ...values,
              error: state.error,
            })
          : values && summary.old
          ? t('No metrics since {{time}}, highest {{highest}} in 24 hours', values)
          : values
          ? t('Latest {{latest}}, highest {{highest}} in 24 hours', values)
          : state.error
          ? t('Could not read it: {{error}}', { error: state.error })
          : points
          ? t('No metrics yet.')
          : t('Reading…')}
      </Typography>
      {summary && points && (
        <ResponsiveContainer width="100%" height={160}>
          <AreaChart
            data={points}
            margin={{ top: 8, right: 8, bottom: 0, left: 0 }}
            accessibilityLayer
          >
            <CartesianGrid vertical={false} stroke={theme.palette.divider} />
            <XAxis
              dataKey="time"
              type="number"
              allowDataOverflow
              domain={[first, now]}
              ticks={ticks(first, now)}
              tickFormatter={clock}
              tick={axis}
              tickLine={false}
              axisLine={{ stroke: theme.palette.divider }}
            />
            <YAxis
              domain={[0, 1]}
              ticks={[0, 0.5, 1]}
              tickFormatter={percent}
              tick={axis}
              tickLine={false}
              axisLine={false}
              width={44}
            />
            <Tooltip content={<PointTooltip />} cursor={{ stroke: ink, strokeWidth: 1 }} />
            <Area
              dataKey="used"
              stroke={line}
              strokeWidth={2}
              fill={line}
              fillOpacity={0.1}
              dot={false}
              isAnimationActive={false}
            />
          </AreaChart>
        </ResponsiveContainer>
      )}
    </Box>
  );
}

function VolumesTable({ state }: { state: Monitored<VolumeUse[]> }) {
  const { t } = useTranslation();
  // Most clusters have no volumes, and metrics that do not arrive are told
  // of with the alerts.
  const failed = state.error && (
    <Alert severity="warning" sx={{ mt: 2 }}>
      {t('Could not read how full the volumes are now: {{error}}', { error: state.error })}
    </Alert>
  );
  if (!state.value?.length) {
    return failed || null;
  }
  return (
    <Box sx={{ mt: 3 }}>
      <Typography variant="body2" sx={{ fontWeight: 500, mb: 1 }}>
        {t('Fullest volumes')}
      </Typography>
      {failed}
      <SimpleTable
        columns={[
          { label: t('Claim'), getter: (v: VolumeUse) => v.claim },
          { label: t('Namespace'), getter: (v: VolumeUse) => v.namespace },
          {
            label: t('Used'),
            getter: (v: VolumeUse) => {
              // The alert for a volume fires at 90%.
              return (
                <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                  <LinearProgress
                    variant="determinate"
                    value={v.used * 100}
                    color={v.used >= 0.9 ? 'error' : v.used >= 0.75 ? 'warning' : 'primary'}
                    aria-label={v.claim}
                    sx={{ flexGrow: 1, height: 8, borderRadius: 4 }}
                  />
                  <span>{percent(v.used)}</span>
                </Box>
              );
            },
          },
        ]}
        data={state.value}
      />
    </Box>
  );
}

export function LoadView({
  cpu,
  memory,
  volumes,
}: {
  cpu: Monitored<LoadPoint[]>;
  memory: Monitored<LoadPoint[]>;
  volumes: Monitored<VolumeUse[]>;
}) {
  const { t } = useTranslation();
  // The section with the alerts says that monitoring is off.
  if (cpu.off) {
    return null;
  }
  return (
    <SectionBox title={t('Load')}>
      <Grid container spacing={4}>
        <Grid item xs={12} md={6}>
          <LoadChart title={t('Processors of all nodes')} state={cpu} />
        </Grid>
        <Grid item xs={12} md={6}>
          <LoadChart title={t('Memory of all nodes')} state={memory} />
        </Grid>
      </Grid>
      <VolumesTable state={volumes} />
    </SectionBox>
  );
}

export function LoadSection({ tenant, cluster }: { tenant: string; cluster: ClusterObject }) {
  const { name, creationTimestamp } = cluster.metadata;
  return (
    <LoadView
      cpu={useLoad(tenant, name, creationTimestamp, 'cpu')}
      memory={useLoad(tenant, name, creationTimestamp, 'memory')}
      volumes={useVolumes(tenant, name)}
    />
  );
}
