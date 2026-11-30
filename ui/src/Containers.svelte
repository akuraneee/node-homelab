<script lang="ts">
  import { onMount, tick } from 'svelte';
  import { ArrowLeft, ArrowRight, Box, CircleHelp, FileText, RefreshCw, Search, TriangleAlert, X } from '@lucide/svelte';
  import { api, endpoint, message } from './api';
  import { bytes, duration, percent } from './format';
  import Modal from './Modal.svelte';
  import type { Container, Detail, Log, Stats } from './types';

  let { csrf, canManage }: { csrf: string; canManage: boolean } = $props();
  let items = $state<Container[] | null>(null);
  let error = $state('');
  let updating = $state(false);
  let details = $state<Record<string, Detail>>({});
  let stats = $state<Record<string, Stats>>({});
  let search = $state('');
  let stateFilter = $state('all');
  let page = $state(0);
  let active = $state<Container | null>(null);
  let inspector = $state<HTMLElement>();
  let opener: HTMLElement | null = null;
  let mode = $state<'inspect' | 'logs'>('inspect');
  let confirm = $state<{ item: Container; operation: string } | null>(null);
  let busy = $state('');
  let logs = $state<Log[]>([]);
  let logState = $state('');
  let stream: EventSource | undefined;
  let outputElement = $state<HTMLElement>();
  const pageSize = 16;
  const stoppedStates = new Set(['created', 'exited', 'dead']);

  let filtered = $derived((items ?? []).filter((v) => (stateFilter === 'all' || v.state === stateFilter || (stateFilter === 'stopped' && stoppedStates.has(v.state))) &&
    (v.name + ' ' + v.image + ' ' + v.project).toLowerCase().includes(search.trim().toLowerCase())));
  let visible = $derived(filtered.slice(page * pageSize, (page + 1) * pageSize));
  let groups = $derived.by(() => {
    const projects = new Map<string, Container[]>();
    for (const item of visible) {
      const name = item.project || 'Standalone';
      const group = projects.get(name);
      if (group) group.push(item);
      else projects.set(name, [item]);
    }
    return [...projects];
  });
  let pages = $derived(Math.max(1, Math.ceil(filtered.length / pageSize)));
  let states = $derived([...new Set((items ?? []).map((v) => v.state).filter((v) => v !== 'running'))].sort());
  let alive = true;

  $effect(() => { if (page >= pages) page = pages - 1; });
  $effect(() => {
    const current = visible;
    if (!current.length) return;
    const controller = new AbortController();
    let inFlight = false;
    async function refreshDetails() {
      if (inFlight) return;
      inFlight = true;
      const nextDetails: Record<string, Detail> = {};
      const nextStats: Record<string, Stats> = {};
      // Split requests into small groups to keep the daemon's stats queue bounded.
      for (let index = 0; index < current.length && !controller.signal.aborted; index += 4) {
        await Promise.all(current.slice(index, index + 4).map(async (item) => {
          await Promise.all([
            api<Detail>('containers/' + item.id, { signal: controller.signal }).then((v) => { nextDetails[item.id] = v; }).catch(() => {}),
            item.state === 'running' ? api<Stats>('containers/' + item.id + '/stats', { signal: controller.signal }).then((v) => { nextStats[item.id] = v; }).catch(() => {}) : Promise.resolve()
          ]);
        }));
      }
      if (!controller.signal.aborted) { details = nextDetails; stats = nextStats; }
      inFlight = false;
    }
    void refreshDetails();
    const timer = window.setInterval(refreshDetails, 10000);
    return () => { controller.abort(); clearInterval(timer); };
  });

  async function load(announce = true) {
    if (updating) return;
    updating = true;
    try {
      const response = await api<Container[]>('containers');
      if (!alive) return;
      const next = response.sort((a, b) => a.project.localeCompare(b.project) || a.name.localeCompare(b.name));
      if (JSON.stringify(items) !== JSON.stringify(next)) items = next;
      if (announce) error = '';
    } catch (err) { if (alive) error = message(err); }
    finally { if (alive) updating = false; }
  }

  onMount(() => {
    void load();
    const refresh = window.setInterval(() => void load(false), 10000);
    return () => { alive = false; clearInterval(refresh); stream?.close(); };
  });

  function open(item: Container, view: 'inspect' | 'logs') {
    stream?.close();
    const fromInventory = document.activeElement instanceof HTMLElement && !inspector?.contains(document.activeElement);
    if (fromInventory) opener = document.activeElement as HTMLElement;
    active = item;
    if (fromInventory) void tick().then(() => inspector?.focus());
    mode = view;
    logs = [];
    if (view === 'inspect') {
      void api<Detail>('containers/' + item.id).then((value) => { details = { ...details, [item.id]: value }; }).catch((err) => { error = message(err); });
      return;
    }
    logState = 'Connecting';
    const connection = new EventSource(endpoint('containers/' + item.id + '/logs'));
    stream = connection;
    connection.onopen = () => { logState = 'Live'; };
    connection.onerror = () => { logState = 'Disconnected or logs unavailable'; connection.close(); };
    connection.addEventListener('log', (event) => {
      logs = [...logs.slice(-199), JSON.parse(event.data) as Log];
      requestAnimationFrame(() => { if (outputElement) outputElement.scrollTop = outputElement.scrollHeight; });
    });
    connection.addEventListener('complete', () => { logState = 'Stream ended'; connection.close(); });
  }

  function close() {
    active = null;
    stream?.close();
    logs = [];
    if (opener?.isConnected) opener.focus();
    opener = null;
  }
  async function change(item: Container, operation: string) {
    confirm = null;
    busy = item.id;
    try {
      await api('containers/' + item.id + '/' + operation, { method: 'POST', body: { confirmed: true }, csrf });
      await load();
    } catch (err) { error = message(err); }
    finally { busy = ''; }
  }

  function uptime(item: Container) {
    const start = details[item.id]?.started;
    return item.state === 'running' && start ? duration(Date.now() / 1000 - new Date(start).getTime() / 1000) : '—';
  }
</script>

<div class="page-heading">
  <div><div class="eyebrow">DOCKER ENGINE</div><h1>Containers</h1><p>Inventory, resource usage and lifecycle controls</p></div>
  <button class="button" onclick={() => load()} disabled={updating}><RefreshCw size={15}/> Refresh</button>
</div>
{#if error}<div class="notice warning" role="alert"><TriangleAlert size={15}/> {error}</div>{/if}
<div class="container-console" class:inspecting={active !== null}>
<section class="panel">
  <div class="panel-heading"><span><Box size={15}/> CONTAINER INVENTORY</span><span class="panel-meta">{items?.length ?? '—'} DISCOVERED</span></div>
  <div class="filter-bar">
    <label class="search"><Search size={15}/><input placeholder="Search containers…" aria-label="Search containers" bind:value={search} oninput={() => page = 0}/></label>
    <label class="select-label"><span class="caption">STATE</span><select aria-label="Filter container state" bind:value={stateFilter} onchange={() => page = 0}><option value="all">All states</option><option value="running">Running</option><option value="stopped">All stopped</option>{#each states.filter((value) => value !== 'stopped') as value}<option>{value}</option>{/each}</select></label>
  </div>
  {#if groups.length}
    {#each groups as [project, containers] (project)}
      <div class="group-label">{project} <span>{containers.length}</span></div>
      <div class="table-scroll"><table class="container-table">
        <thead><tr><th>Container</th><th>Status</th><th>CPU / RAM</th><th>Network RX / TX</th><th>Published ports</th><th>Controls</th></tr></thead>
        <tbody>
          {#each containers as item (item.id)}
            <tr class:selected={active?.id === item.id}>
              <th scope="row"><button class="link-button" onclick={() => open(item, 'inspect')}>{item.name}</button><small>{item.image}</small></th>
              <td><span class="status-label" class:positive={item.state === 'running'}>{item.state}</span><small>{details[item.id]?.health || 'No health data'} · {uptime(item)}</small></td>
              <td>{percent(stats[item.id]?.cpu, 1)}<small>{bytes(stats[item.id]?.memory)}</small></td>
              <td>{bytes(stats[item.id]?.rx)}<small>{bytes(stats[item.id]?.tx)}</small></td>
              <td>{item.ports.map((p) => p.public + ':' + p.private + '/' + p.type).join(', ') || '—'}</td>
              <td><div class="button-row tight">
                <button class="icon-button framed" aria-label={'Inspect ' + item.name} title="Inspect" onclick={() => open(item, 'inspect')}><CircleHelp size={15}/></button>
                <button class="icon-button framed" aria-label={'Logs for ' + item.name} title="Logs" onclick={() => open(item, 'logs')}><FileText size={15}/></button>
                {#if canManage && item.manage}
                  {#if item.state === 'running'}
                    <button class="button compact-button" disabled={busy !== ''} onclick={() => confirm = { item, operation: 'stop' }}>Stop</button>
                    <button class="button compact-button" disabled={busy !== ''} onclick={() => confirm = { item, operation: 'restart' }}>Restart</button>
                  {:else if item.state === 'created' || item.state === 'exited'}
                    <button class="button compact-button" disabled={busy !== ''} onclick={() => change(item, 'start')}>Start</button>
                  {/if}
                {/if}
              </div></td>
            </tr>
          {/each}
        </tbody>
      </table></div>
    {/each}
  {:else}
    <div class="empty">{items ? (items.length ? 'No containers match these filters.' : 'No containers discovered.') : (error ? 'Docker inventory unavailable.' : 'Loading container inventory…')}</div>
  {/if}
  {#if pages > 1}<div class="pagination"><button class="icon-button framed" aria-label="Previous page" disabled={page === 0} onclick={() => page--}><ArrowLeft size={15}/></button><span>{page + 1} / {pages}</span><button class="icon-button framed" aria-label="Next page" disabled={page + 1 >= pages} onclick={() => page++}><ArrowRight size={15}/></button></div>{/if}
</section>

{#if active}
  <section class="panel container-inspector" aria-labelledby="inspect-title" tabindex="-1" bind:this={inspector}>
    <div class="panel-heading">
      <h2 id="inspect-title">{active.name}</h2>
      <button class="icon-button" type="button" aria-label="Close container details" onclick={close}><X size={15}/></button>
    </div>
    <div class="panel-body">
    <div class="button-row modal-tabs"><button class="button" class:primary={mode === 'inspect'} onclick={() => active && open(active, 'inspect')}>Inspect</button><button class="button" class:primary={mode === 'logs'} onclick={() => active && open(active, 'logs')}>Logs</button></div>
    {#if mode === 'logs'}
      <div class="measure"><span>{logState}</span>{#if logState !== 'Live'}<button class="button compact-button" onclick={() => active && open(active, 'logs')}>Reconnect</button>{/if}</div>
      <pre class="log-output" bind:this={outputElement} aria-label="Container logs">{#each logs as entry}<span class:warning-text={entry.stream === 'stderr' || entry.stream === 'error'}>{entry.text}</span>{:else}<span class="muted">Waiting for output…</span>{/each}</pre>
    {:else if details[active.id]}
      {@const info = details[active.id]}
      <dl class="detail-list">
        <div><dt>ID</dt><dd>{info.id}</dd></div><div><dt>Image</dt><dd>{active.image}</dd></div><div><dt>Compose project</dt><dd>{info.project || 'Standalone'}</dd></div>
        <div><dt>State</dt><dd>{info.state}</dd></div><div><dt>Health</dt><dd>{info.health || 'Unavailable'}</dd></div><div><dt>Started</dt><dd>{info.started || '—'}</dd></div>
        <div><dt>Restarts</dt><dd>{info.restartCount}</dd></div><div><dt>Exit code</dt><dd>{info.exitCode}</dd></div><div><dt>User</dt><dd>{info.user || 'Image default'}</dd></div>
        <div><dt>Lifecycle policy</dt><dd>{info.manage ? 'Label enabled' : 'Read only'}</dd></div>
      </dl>
    {:else}<div class="empty">{error || 'Loading container details…'}</div>{/if}
    </div>
  </section>
{/if}
</div>
{#if confirm}
  <Modal title={'CONFIRM ' + confirm.operation.toUpperCase()} onclose={() => confirm = null}>
    <p>{confirm.operation === 'stop' ? 'Stop' : 'Restart'} <strong>{confirm.item.name}</strong>? This may interrupt the service.</p>
    <div class="button-row dialog-actions"><button class="button" onclick={() => confirm = null}>Cancel</button><button class="button danger" onclick={() => confirm && change(confirm.item, confirm.operation)}>{confirm.operation}</button></div>
  </Modal>
{/if}
