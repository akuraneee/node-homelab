<script lang="ts">
  import { HardDrive, Layers, TriangleAlert } from '@lucide/svelte';
  import { bytes, percent, ratio, temperature } from './format';
  import type { Metrics } from './types';

  let { metrics }: { metrics: Metrics | null } = $props();
  let host = $derived(metrics?.host);
</script>

<div class="page-heading"><div><div class="eyebrow">HOST HARDWARE</div><h1>Storage</h1><p>Filesystems, disks and software RAID</p></div></div>
{#if !metrics?.available}<div class="notice" role="status"><TriangleAlert size={15}/>{host ? 'Host collector disconnected. Showing the last sample.' : 'Waiting for the host collector.'}</div>{/if}

<section class="panel section-spacing">
  <div class="panel-heading"><span><Layers size={15}/> MOUNTED FILESYSTEMS</span><span class="panel-meta">{host?.mounts.length ?? '—'} FOUND</span></div>
  {#if host?.mounts.length}
    <div class="panel-body storage-grid">
      {#each host.mounts as mount, index (mount.path + mount.device + index)}
        {@const usage = ratio(mount.used, mount.total)}
        <article>
          <h3>{mount.path}</h3>
          <dl class="detail-list">
            <div><dt>Source</dt><dd>{mount.device} · {mount.type}</dd></div>
            <div><dt>Used / Total</dt><dd>{bytes(mount.used)} / {bytes(mount.total)}</dd></div>
            <div><dt>Available</dt><dd>{bytes(mount.available)}</dd></div>
            <div><dt>Utilization</dt><dd>{percent(usage)}</dd></div>
          </dl>
          {#if usage != null}<progress max="100" value={usage} aria-label={mount.path + ' usage'}></progress>{/if}
        </article>
      {/each}
    </div>
  {:else}<div class="empty">{host ? 'No matching filesystems found.' : 'Filesystem data unavailable.'}</div>{/if}
</section>

<section class="panel section-spacing">
  <div class="panel-heading"><span><HardDrive size={15}/> PHYSICAL DISKS</span><span class="panel-meta">READ ONLY</span></div>
  {#if host?.disks.length}
    <div class="table-scroll"><table>
      <thead><tr><th>Device</th><th>Model</th><th>Capacity</th><th>Temperature</th><th>SMART</th></tr></thead>
      <tbody>{#each host.disks as disk (disk.name)}<tr><th scope="row">{disk.name}</th><td>{disk.model || '—'}</td><td>{bytes(disk.size)}</td><td>{temperature(disk.temperature)}</td><td><span class:warning-text={disk.smart === 'failed'}>{disk.smart || 'Unavailable'}</span></td></tr>{/each}</tbody>
    </table></div>
  {:else}<div class="empty">{host ? 'No physical disks detected.' : 'Physical disk data unavailable.'}</div>{/if}
</section>

<section class="panel section-spacing">
  <div class="panel-heading"><span>LINUX SOFTWARE RAID</span><span class="panel-meta">{host?.arrays.length ?? '—'} ARRAYS</span></div>
  {#if host?.arrays.length}
    <div class="panel-body storage-grid">
      {#each host.arrays as item (item.name)}
        <article class="raid">
          <h3>{item.name} · {item.level || 'RAID'}</h3>
          <dl class="detail-list">
            <div><dt>Status</dt><dd class:warning-text={(item.degraded ?? 0) > 0}>{(item.degraded ?? 0) > 0 ? 'DEGRADED' : item.state || 'UNKNOWN'}</dd></div>
            <div><dt>Synchronization</dt><dd>{item.sync || 'Unavailable'} {item.progress == null ? '' : percent(item.progress, 1)}</dd></div>
            {#each item.members as member (member.name)}<div><dt>{member.name}</dt><dd>{member.state || 'Unknown'}</dd></div>{/each}
          </dl>
          {#if item.progress != null}<progress aria-label={item.name + ' synchronization'} max="100" value={item.progress}></progress>{/if}
        </article>
      {/each}
    </div>
  {:else}<div class="empty">{host?.raidAvailable ? 'No Linux software RAID arrays detected.' : 'Software RAID data unavailable.'}</div>{/if}
</section>
