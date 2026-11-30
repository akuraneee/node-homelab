<script lang="ts">
  import { throughput } from './format';
  import type { Point } from './types';

  type Field = Exclude<keyof Point, 'time'>;
  let { points, fields, range, fixedMax, label }: {
    points: Point[]; fields: Field[]; range: string; fixedMax?: number; label: string;
  } = $props();
  const seconds: Record<string, number> = { '1h': 3600, '24h': 86400, '7d': 604800, '30d': 2592000 };
  const intervals: Record<string, number> = { '1h': 60, '24h': 300, '7d': 1800, '30d': 7200 };
  let end = $derived(Math.max(Date.now() / 1000, points.at(-1)?.time ?? 0));
  let begin = $derived(end - (seconds[range] ?? 3600));
  let usable = $derived(points.filter((p) => p.time >= begin - 1));
  let max = $derived(fixedMax ?? Math.max(1024, ...usable.flatMap((p) => fields.map((key) => p[key] ?? 0))));
  const height = 240;
  let paths = $derived(fields.map((key) => {
    let path = '', previous = 0;
    const markers: { x: number; y: number }[] = [];
    for (const point of usable) {
      const value = point[key];
      if (value == null) { previous = 0; continue; }
      const x = Math.max(0, Math.min(600, (point.time - begin) / (end - begin) * 600));
      const y = height - (3 + Math.max(0, Math.min(1, value / max)) * (height - 6));
      path += (previous && point.time - previous <= (intervals[range] ?? 60) * 1.8 ? 'L' : 'M') + x.toFixed(2) + ',' + y.toFixed(2);
      previous = point.time;
      markers.push({ x, y });
    }
    return { path, last: markers.at(-1) };
  }));
  let populated = $derived(paths.some((series) => series.last !== undefined));
  let labels = $derived(range === '1h' ? ['−60m', '−45m', '−30m', '−15m', 'Now'] :
    range === '24h' ? ['−24h', '−18h', '−12h', '−6h', 'Now'] :
    range === '7d' ? ['−7d', '−5.25d', '−3.5d', '−1.75d', 'Now'] : ['−30d', '−22.5d', '−15d', '−7.5d', 'Now']);
</script>

<div class="chart" class:chart-rate={fixedMax === undefined} role="img" aria-label={populated ? label : label + '. No samples yet.'}>
  <div class="chart-axis"><span>{fixedMax ? fixedMax + '%' : throughput(max)}</span><span>{fixedMax ? fixedMax / 2 + '%' : throughput(max / 2)}</span><span>0</span></div>
  <div class="chart-main">
    <div class="chart-plot">
      <svg viewBox={'0 0 600 ' + height} preserveAspectRatio="none" aria-hidden="true">
        {#each [0, .25, .5, .75, 1] as fraction}
          <line class="grid-line" x1={fraction * 600} x2={fraction * 600} y1="0" y2={height} vector-effect="non-scaling-stroke" />
          <line class="grid-line" x1="0" x2="600" y1={fraction * height} y2={fraction * height} vector-effect="non-scaling-stroke" />
        {/each}
        {#each paths as series, index}
          <path class:secondary={index > 0} d={series.path} vector-effect="non-scaling-stroke" class="chart-line" />
          {#if series.last}<circle class:secondary={index > 0} cx={Math.min(597, series.last.x)} cy={series.last.y} r="3" class="chart-dot" />{/if}
        {/each}
      </svg>
      {#if !populated}<span class="chart-empty">Awaiting samples</span>{/if}
    </div>
    <div class="chart-time">{#each labels as tick}<span>{tick}</span>{/each}</div>
  </div>
</div>
