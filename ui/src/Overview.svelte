<script lang="ts">
  import Chart from './Chart.svelte';
  import { bytes, duration, percent, ratio, temperature, throughput } from './format';
  import type { Metrics, Point, Shortcut } from './types';

  let { metrics, points, range, setRange, navigate, pinned = [], openAction }: {
    metrics: Metrics | null; points: Point[]; range: string; setRange: (value: string) => void;
    navigate: (slug: string) => void; pinned?: Shortcut[]; openAction: (id: number) => void;
  } = $props();

  type Series = Exclude<keyof Point, 'time'>;
  const instruments: { name: string; label: string; fields: Series[]; legend: string[]; fixedMax?: number }[] = [
    { name: 'CPU', label: 'Historical CPU utilization', fields: ['cpu'], legend: ['Utilization'], fixedMax: 100 },
    { name: 'RAM', label: 'Historical RAM utilization', fields: ['ram'], legend: ['Physical memory'], fixedMax: 100 },
    { name: 'Network', label: 'Historical network throughput', fields: ['rx', 'tx'], legend: ['Download', 'Upload'] },
    { name: 'Disk', label: 'Historical disk throughput', fields: ['read', 'write'], legend: ['Read', 'Write'] }
  ];
  let selected = $state(0);
  let instrument = $derived(instruments[selected]);
  let host = $derived(metrics?.host);
  let ram = $derived(ratio(host?.ramUsed, host?.ramTotal));
  let mount = $derived(host?.mounts.find((v) => v.path === '/') ?? host?.mounts[0]);
  let degraded = $derived(host?.arrays.filter((v) => (v.degraded ?? 0) > 0) ?? []);
  let readings = $derived([
    { label: 'CPU utilization', value: percent(host?.cpu, 1) },
    { label: 'Memory', value: host?.ramUsed == null ? '—' : bytes(host.ramUsed) + ' / ' + bytes(host.ramTotal) },
    { label: 'CPU temperature', value: temperature(host?.temperature) },
    { label: 'Uptime', value: duration(host?.uptime) },
    { label: 'Containers', value: metrics?.containers ? metrics.containers.running + ' running / ' + metrics.containers.stopped + ' stopped' : '—' },
    { label: 'RAID', value: degraded.length ? degraded.length + ' degraded' : host?.arrays.length ? host.arrays.length + ' detected' : host?.raidAvailable ? 'No arrays' : '—' },
    { label: 'Load (1 / 5 / 15 min)', value: host?.load.map((v) => v.toFixed(2)).join(' / ') || '—' },
    { label: 'Swap', value: host?.swapTotal === 0 ? 'Disabled' : host?.swapUsed == null ? '—' : bytes(host.swapUsed) + ' / ' + bytes(host.swapTotal) },
    { label: 'Disk capacity', value: mount?.used == null ? '—' : bytes(mount.used) + ' / ' + bytes(mount.total) },
    { label: 'Disk available', value: bytes(mount?.available) },
    { label: 'Operating system', value: host?.os || '—' },
    { label: 'Kernel', value: host?.kernel || '—' }
  ]);
  let current = $derived([
    [percent(host?.cpu, 1)], [percent(ram, 1)],
    [throughput(host?.rx), throughput(host?.tx)],
    [throughput(host?.read), throughput(host?.write)]
  ][selected]);
</script>

<div class="page-heading overview-heading"><h1>Overview</h1></div>

{#if !metrics}
  <div class="notice" role="status">Connecting to telemetry…</div>
{:else if !metrics.available}
  <div class="notice" role="status">{host ? 'Host collector disconnected. Showing the last sample.' : 'Host collector unavailable. Start the native NODE collector to receive host telemetry.'}</div>
{/if}
{#if degraded.length}
  <div class="notice warning" role="alert">Degraded RAID array: {degraded.map((v) => v.name).join(', ')} <button class="text-button" onclick={() => navigate('storage')}>View storage →</button></div>
{/if}

<div class="overview-grid">
  <section class="host-readings" aria-labelledby="host-status-title">
    <h2 id="host-status-title">Host status</h2>
    <dl class="detail-list leader-list">
      {#each readings as reading (reading.label)}
        <div><dt>{reading.label}</dt><dd class:warning-text={reading.label === 'RAID' && degraded.length > 0}>{reading.value}</dd></div>
      {/each}
    </dl>

    {#if host?.cores.length}
      <div class="core-readings">
        <h2>CPU cores</h2>
        <dl class="detail-list leader-list">
          {#each host.cores.slice(0, 8) as core (core.name)}
            <div><dt>{core.name.replace('cpu', 'Core ')}</dt><dd>{percent(core.usage, 1)}</dd></div>
          {/each}
        </dl>
        {#if host.cores.length > 8}
          <details class="more-cores">
            <summary>Show {host.cores.length - 8} more cores</summary>
            <dl class="detail-list leader-list">
              {#each host.cores.slice(8) as core (core.name)}
                <div><dt>{core.name.replace('cpu', 'Core ')}</dt><dd>{percent(core.usage, 1)}</dd></div>
              {/each}
            </dl>
          </details>
        {/if}
      </div>
    {/if}
  </section>

  <section class="telemetry" aria-labelledby="telemetry-title">
    <h2 id="telemetry-title">Telemetry</h2>
    <div class="console-options" role="group" aria-label="Telemetry metric">
      {#each instruments as option, index (option.name)}
        <button aria-pressed={selected === index} onclick={() => selected = index}>{option.name}</button>
      {/each}
    </div>
    <Chart {points} fields={instrument.fields} {range} fixedMax={instrument.fixedMax} label={instrument.label} />
    <div class="telemetry-controls">
      <div class="console-options" role="group" aria-label="Telemetry time range">
        {#each ['1h', '24h', '7d', '30d'] as item}
          <button aria-pressed={range === item} onclick={() => setRange(item)}>{item}</button>
        {/each}
      </div>
      <dl class="plot-legend">
        {#each instrument.legend as label, index (label)}
          <div><dt class:secondary={index > 0}>{label}</dt><dd>{current[index]}</dd></div>
        {/each}
      </dl>
    </div>
  </section>
</div>

{#if pinned.length}
  <section class="pinned-panel">
    <h2>Pinned actions</h2>
    <div class="button-row">{#each pinned as item (item.id)}<button class="button" onclick={() => openAction(item.id)}>{item.name} →</button>{/each}</div>
  </section>
{/if}
