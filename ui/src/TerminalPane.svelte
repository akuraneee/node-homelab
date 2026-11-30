<script lang="ts">
  import { onMount } from 'svelte';
  import { Terminal } from '@xterm/xterm';
  import { FitAddon } from '@xterm/addon-fit';
  import { Link, Unplug } from '@lucide/svelte';
  import '@xterm/xterm/css/xterm.css';
  import { api, message } from './api';
  import type { Target } from './types';

  let { csrf, targets, visible }: { csrf: string; targets: Target[]; visible: boolean } = $props();
  let element: HTMLDivElement;
  let target = $state('');
  let status = $state<'idle' | 'opening' | 'connected' | 'closed' | 'error'>('idle');
  let detail = $state('');
  let control = $state(false);
  let terminal: Terminal;
  let fitting: FitAddon;
  let socket: WebSocket | undefined;
  let alive = true;
  let connection = 0;
  let frame = 0;
  const encoder = new TextEncoder();

  $effect(() => {
    if (!target && targets.length) target = targets[0].id;
  });
  $effect(() => {
    if (visible) requestAnimationFrame(fit);
  });

  function fit() {
    if (!visible || !alive || !fitting || !element?.offsetWidth) return;
    fitting.fit();
  }
  function transmit(data: string) {
    if (socket?.readyState !== WebSocket.OPEN || status !== 'connected') return;
    if (socket.bufferedAmount > 128 * 1024) { disconnect('Connection closed because the input queue is full.'); return; }
    if (control) {
      if (data.length === 1 && /[a-zA-Z@[\\\]^_]/.test(data)) data = String.fromCharCode(data.toUpperCase().charCodeAt(0) & 31);
      control = false;
    }
    const encoded = encoder.encode(data);
    for (let index = 0; index < encoded.length; index += 8192) socket.send(encoded.slice(index, index + 8192));
  }
  function resize() {
    if (socket?.readyState === WebSocket.OPEN && status === 'connected') socket.send(JSON.stringify({ type: 'resize', cols: terminal.cols, rows: terminal.rows }));
  }
  function disconnect(text = 'Disconnected') {
    connection++;
    socket?.close();
    socket = undefined;
    status = 'closed';
    detail = text;
    control = false;
    if (terminal) terminal.options.disableStdin = true;
  }

  async function connect() {
    if (!target || status === 'connected' || status === 'opening') return;
    const generation = ++connection;
    status = 'opening';
    detail = 'Connecting to SSH…';
    terminal.reset();
    try {
      const result = await api<{ ticket: string }>('terminal/ticket', { method: 'POST', body: { target }, csrf });
      if (!alive || generation !== connection) return;
      const origin = location.origin.replace(/^http/, 'ws');
      const ws = new WebSocket(origin + '/api/v1/terminal/connect', 'node.ssh.' + result.ticket);
      socket = ws;
      ws.binaryType = 'arraybuffer';
      ws.onmessage = (event) => {
        if (generation !== connection) return;
        if (event.data instanceof ArrayBuffer) { terminal.write(new Uint8Array(event.data)); return; }
        const data = JSON.parse(event.data);
        detail = data.message;
        if (data.type === 'ready') { status = 'connected'; terminal.options.disableStdin = false; fit(); resize(); terminal.focus(); }
        if (data.type === 'error') status = 'error';
        if (data.type === 'closed') status = 'closed';
      };
      ws.onerror = () => { if (generation === connection) { status = 'error'; detail = 'WebSocket connection failed.'; } };
      ws.onclose = () => {
        if (generation !== connection) return;
        terminal.options.disableStdin = true;
        if (status === 'opening' || status === 'connected') { status = 'closed'; detail = 'Disconnected'; }
      };
    } catch (err) { if (alive && generation === connection) { status = 'error'; detail = message(err); } }
  }

  onMount(() => {
    terminal = new Terminal({
      fontFamily: '"IBM Plex Mono", monospace', fontSize: 13, cursorBlink: true, scrollback: 1200,
      disableStdin: true, allowProposedApi: false, allowTransparency: false,
      theme: { background: '#000000', foreground: '#eeeeee', cursor: '#eeeeee', selectionBackground: '#444444', black: '#161616', brightBlack: '#808080' }
    });
    fitting = new FitAddon();
    terminal.loadAddon(fitting);
    terminal.open(element);
    terminal.onData(transmit);
    terminal.onResize(resize);
    const observer = new ResizeObserver(() => { cancelAnimationFrame(frame); frame = requestAnimationFrame(fit); });
    observer.observe(element);
    fit();
    return () => { alive = false; connection++; socket?.close(); observer.disconnect(); cancelAnimationFrame(frame); terminal.dispose(); };
  });
</script>

<div class="terminal-pane" hidden={!visible}>
  <div class="terminal-toolbar">
    <label class="select-label"><span class="caption">SSH TARGET</span><select aria-label="SSH target" bind:value={target} disabled={status === 'opening' || status === 'connected'}>{#each targets as host (host.id)}<option value={host.id}>{host.name} · {host.user}</option>{/each}</select></label>
    {#if status === 'opening' || status === 'connected'}<button class="button" onclick={() => disconnect()}><Unplug size={15}/> Disconnect</button>
    {:else}<button class="button primary" disabled={!target} onclick={connect}><Link size={15}/> Connect</button>{/if}
  </div>
  <div class="terminal-surface">
    {#if status === 'idle'}<div class="terminal-placeholder"><code>$</code><span>Choose a configured host and connect.</span></div>{/if}
    <div bind:this={element} class="xterm-mount" aria-label="SSH terminal output"></div>
  </div>
  <div class="terminal-footer"><span class="status-label" class:positive={status === 'connected'} class:warning-text={status === 'error'}>{status === 'idle' ? 'Idle' : status}</span><span role="status">{detail}</span></div>
  <div class="terminal-keys" aria-label="Terminal keys">
    <button class="button compact-button" class:primary={control} aria-pressed={control} disabled={status !== 'connected'} onclick={() => control = !control}>Ctrl</button>
    {#each [['Esc', '\x1b'], ['Tab', '\t'], ['↑', '\x1b[A'], ['↓', '\x1b[B'], ['←', '\x1b[D'], ['→', '\x1b[C'], ['Ctrl+C', '\x03']] as [label, sequence]}
      <button class="button compact-button" disabled={status !== 'connected'} onclick={() => transmit(sequence)}>{label}</button>
    {/each}
  </div>
</div>
