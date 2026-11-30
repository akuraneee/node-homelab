<script lang="ts">
  import { onMount } from 'svelte';
  import { Archive, ArrowDown, ArrowUp, Clock3, HardDrive, Music2, Pin, Play, Plus, RefreshCw, SquarePen, TerminalSquare, TriangleAlert } from '@lucide/svelte';
  import { api, endpoint, message } from './api';
  import { duration, timestamp } from './format';
  import Modal from './Modal.svelte';
  import type { Command, Log, Run, Shortcut } from './types';

  let { csrf, focus, onChange }: { csrf: string; focus: number | null; onChange: () => void } = $props();
  const glyphs = { terminal: TerminalSquare, music: Music2, refresh: RefreshCw, archive: Archive, drive: HardDrive };
  let items = $state<Shortcut[] | null>(null);
  let commands = $state<Command[]>([]);
  let runs = $state<Run[]>([]);
  let error = $state('');
  let pending = $state(false);
  let draft = $state<Shortcut | null>(null);
  let confirm = $state<Shortcut | null>(null);
  let selected = $state<Run | null>(null);
  let logs = $state<Log[]>([]);
  let output = $state<HTMLElement>();
  let streamState = $state('');
  let stream: EventSource | undefined;
  let alive = true;

  let lastRuns = $derived(new Map([...runs].reverse().map((run) => [run.shortcut, run])));
  let available = $derived(new Set(commands.map((command) => command.id)));

  function commandName(id: string) {
    return id.startsWith('script:') ? id.slice('script:'.length) : id;
  }

  async function load() {
    try {
      const [shortcuts, choices, history] = await Promise.all([api<Shortcut[]>('actions/shortcuts'), api<Command[]>('actions/commands'), api<Run[]>('actions/runs')]);
      if (!alive) return;
      items = shortcuts;
      commands = choices;
      runs = history;
    } catch (err) { if (alive) error = message(err); }
  }

  onMount(() => {
    void load();
    const timer = window.setInterval(() => {
      void api<Run[]>('actions/runs').then((values) => { if (alive) runs = values; }).catch(() => {});
    }, 5000);
    return () => { alive = false; clearInterval(timer); stream?.close(); };
  });

  function create() {
    if (!commands.length) return;
    draft = { id: 0, name: '', description: '', icon: 'terminal', category: '', command: commands[0].id, pinned: false, confirm: true, position: items?.length ?? 0 };
  }

  async function save() {
    if (!draft || pending) return;
    pending = true;
    error = '';
    try {
      const id = draft.id;
      await api('actions/shortcuts' + (id ? '/' + id : ''), { method: id ? 'PUT' : 'POST', body: draft, csrf });
      draft = null;
      await load();
      onChange();
    } catch (err) { error = message(err); }
    finally { pending = false; }
  }

  async function reorder(index: number, offset: number) {
    if (!items || pending) return;
    const ids = items.map((item) => item.id);
    const target = index + offset;
    if (target < 0 || target >= ids.length) return;
    [ids[index], ids[target]] = [ids[target], ids[index]];
    pending = true;
    try { await api('actions/reorder', { method: 'POST', body: { ids }, csrf }); await load(); onChange(); }
    catch (err) { error = message(err); }
    finally { pending = false; }
  }

  function ask(item: Shortcut) {
    if (item.confirm) confirm = item; else void start(item, false);
  }
  async function start(item: Shortcut, confirmed: boolean) {
    if (pending) return;
    confirm = null;
    pending = true;
    error = '';
    try {
      const run = await api<Run>('actions/shortcuts/' + item.id + '/run', { method: 'POST', body: { confirmed }, csrf });
      runs = [run, ...runs];
      watch(run);
    } catch (err) { error = message(err); }
    finally { pending = false; }
  }
  function watch(run: Run) {
    stream?.close();
    selected = run;
    logs = [];
    streamState = 'Connecting';
    const connection = new EventSource(endpoint('actions/runs/' + run.id + '/logs'));
    stream = connection;
    connection.onopen = () => { streamState = 'Live'; };
    connection.onerror = () => { streamState = 'Disconnected · reconnecting'; };
    for (const eventName of ['stdout', 'stderr', 'complete']) {
      connection.addEventListener(eventName, (event) => {
        const value = JSON.parse(event.data) as Log;
        if (value.type === 'complete') {
          streamState = value.status ?? 'Complete';
          selected = selected ? { ...selected, status: streamState, exitCode: value.exitCode ?? null } : null;
          connection.close();
          void load();
        }
        if (value.text) logs = [...logs.slice(-127), value];
        requestAnimationFrame(() => { if (output) output.scrollTop = output.scrollHeight; });
      });
    }
  }
  function closeLog() { stream?.close(); selected = null; }
  async function cancel() {
    if (!selected || pending) return;
    pending = true;
    try { await api('actions/runs/' + selected.id + '/cancel', { method: 'POST', csrf }); streamState = 'Cancellation requested'; }
    catch (err) { error = message(err); }
    finally { pending = false; }
  }
</script>

<div class="page-heading">
  <div><div class="eyebrow">AUTOMATION</div><h1>Actions</h1><p>Registered scripts and execution history</p></div>
  <button class="button primary" onclick={create} disabled={!commands.length}><Plus size={16}/> Add shortcut</button>
</div>
{#if error}<div class="notice warning" role="alert"><TriangleAlert size={15}/> {error}</div>{/if}
<section class="panel section-spacing">
  <div class="panel-heading"><span><TerminalSquare size={15}/> SCRIPT SHORTCUTS</span><span class="panel-meta">{items?.length ?? '—'} REGISTERED</span></div>
  {#if items?.length}
    <div class="action-list">
      {#each items as item, index (item.id)}
        {@const Glyph = glyphs[item.icon as keyof typeof glyphs] ?? TerminalSquare}
        {@const latest = lastRuns.get(item.id)}
        {@const command = commands.find((v) => v.id === item.command)}
        <article class="action-item" class:highlight={focus === item.id}>
          <div class="action-icon"><Glyph size={20}/></div>
          <div class="action-content"><h2>{item.name} {#if item.pinned}<Pin size={13} aria-label="Pinned"/>{/if}</h2>
            {#if item.description}<p>{item.description}</p>{/if}
            <span class="caption">{item.category ? item.category + ' / ' : ''}{command ? command.target + ' / ' + duration(command.timeout) : 'Command unavailable'}</span>
          </div>
          <div class="action-last"><span>{latest?.status ?? 'Never run'}</span><span class="caption">{timestamp(latest?.started)}</span></div>
          <div class="button-row tight action-controls">
            <button class="icon-button framed" aria-label={'Move ' + item.name + ' up'} disabled={index === 0 || pending} onclick={() => reorder(index, -1)}><ArrowUp size={14}/></button>
            <button class="icon-button framed" aria-label={'Move ' + item.name + ' down'} disabled={index + 1 === items?.length || pending} onclick={() => reorder(index, 1)}><ArrowDown size={14}/></button>
            <button class="icon-button framed" aria-label={'Edit ' + item.name} onclick={() => draft = { ...item }}><SquarePen size={14}/></button>
            <button class="button compact-button primary" disabled={!available.has(item.command) || latest?.status === 'running' || pending} onclick={() => ask(item)}><Play size={13}/> Run</button>
          </div>
        </article>
      {/each}
    </div>
  {:else}<div class="empty">{items === null ? (error ? 'Shortcuts unavailable.' : 'Loading shortcuts…') : (commands.length ? 'No shortcuts yet. Add a shortcut to a script or registered command.' : 'No commands available. Check the local runner and its script directory, or register a command in YAML.')}</div>{/if}
</section>

<section class="panel">
  <div class="panel-heading"><span><Clock3 size={15}/> RECENT EXECUTIONS</span></div>
  {#if runs.length}
    <div class="table-scroll"><table><thead><tr><th>Command</th><th>Started</th><th>Status</th><th>Exit code</th><th>Output</th></tr></thead>
      <tbody>{#each runs as run (run.id)}<tr><th scope="row">{commandName(run.command)}</th><td>{timestamp(run.started)}</td><td><span class="status-label" class:positive={run.status === 'succeeded'}>{run.status}</span></td><td>{run.exitCode ?? '—'}</td><td><button class="button compact-button" onclick={() => watch(run)}>View log</button></td></tr>{/each}</tbody>
    </table></div>
  {:else}<div class="empty">No scripts have run yet.</div>{/if}
</section>

{#if draft}
  <Modal title={draft.id ? 'EDIT SHORTCUT' : 'ADD SHORTCUT'} onclose={() => draft = null}>
    <form class="form-grid" onsubmit={(event) => { event.preventDefault(); void save(); }}>
      {#if error}<div class="notice warning" role="alert">{error}</div>{/if}
      <label>Name<input bind:value={draft.name} maxlength="96" required/></label>
      <label>Description<textarea bind:value={draft.description} maxlength="512" rows="3"></textarea></label>
      <label>Script or command<select bind:value={draft.command} required>
        {#if !available.has(draft.command)}<option value={draft.command}>{commandName(draft.command)} (unavailable)</option>{/if}
        {#each commands as command (command.id)}<option value={command.id}>{commandName(command.id)} · {command.target}</option>{/each}
      </select></label>
      <div class="form-columns"><label>Category<input bind:value={draft.category} maxlength="64"/></label><label>Icon<select bind:value={draft.icon}>{#each Object.keys(glyphs) as label}<option>{label}</option>{/each}</select></label></div>
      <label class="check"><input type="checkbox" bind:checked={draft.pinned}/> Pin to overview</label>
      <label class="check"><input type="checkbox" bind:checked={draft.confirm}/> Confirm before execution</label>
      <div class="button-row dialog-actions"><button type="button" class="button" onclick={() => draft = null}>Cancel</button><button class="button primary" disabled={pending || !available.has(draft.command)}>Save shortcut</button></div>
    </form>
  </Modal>
{/if}
{#if confirm}
  <Modal title="CONFIRM EXECUTION" onclose={() => confirm = null}>
    <p>Run <strong>{confirm.name}</strong> using the registered server command?</p>
    <div class="button-row dialog-actions"><button class="button" onclick={() => confirm = null}>Cancel</button><button class="button primary" onclick={() => confirm && start(confirm, true)}>Run action</button></div>
  </Modal>
{/if}
{#if selected}
  <Modal title={'EXECUTION / ' + commandName(selected.command)} onclose={closeLog}>
    <div class="measure"><span>{streamState} {selected.exitCode == null ? '' : '· exit ' + selected.exitCode}</span>{#if selected.status === 'running'}<button class="button danger compact-button" disabled={pending} onclick={cancel}>Cancel run</button>{/if}</div>
    {#if error}<div class="notice warning" role="alert">{error}</div>{/if}
    <pre class="log-output" bind:this={output} aria-label="Action output">{#each logs as line}<span class:warning-text={line.type === 'stderr'}>{line.text}{line.type === 'complete' ? '\n' : ''}</span>{:else}<span class="muted">{selected.status === 'running' ? 'Waiting for output…' : 'No retained output for this run.'}</span>{/each}</pre>
  </Modal>
{/if}
