<script lang="ts">
  import { onMount, tick } from 'svelte';
  import { ArrowRight, TriangleAlert } from '@lucide/svelte';
  import { api, APIError, endpoint, message } from './api';
  import Actions from './Actions.svelte';
  import Containers from './Containers.svelte';
  import Overview from './Overview.svelte';
  import SettingsPage from './Settings.svelte';
  import Storage from './Storage.svelte';
  import { ratio, timestamp } from './format';
  import type { Identity, Metrics, Point, Settings, Shortcut } from './types';

  const sections = [
    { slug: 'overview', label: 'Overview' },
    { slug: 'containers', label: 'Containers' },
    { slug: 'storage', label: 'Storage' },
    { slug: 'actions', label: 'Actions' },
    { slug: 'terminal', label: 'Terminal' },
    { slug: 'settings', label: 'Settings' }
  ];
  function pathSection() {
    const part = location.pathname.replace(/^\/+|\/+$/g, '');
    return sections.some((item) => item.slug === part) ? part : 'overview';
  }

  let current = $state(pathSection());
  let identity = $state<Identity | null>(null);
  let authMode = $state('');
  let loading = $state(true);
  let authError = $state('');
  let authBusy = $state(false);
  let user = $state('');
  let password = $state('');
  let metrics = $state<Metrics | null>(null);
  let connected = $state(false);
  let settings = $state<Settings | null>(null);
  let integrationsError = $state('');
  let pinned = $state<Shortcut[]>([]);
  let actionFocus = $state<number | null>(null);
  let range = $state('1h');
  let recorded = $state<Point[]>([]);
  let recent = $state<Point[]>([]);
  let historyError = $state('');
  let historyGeneration = 0;
  let stream: EventSource | undefined;
  let main = $state<HTMLElement>();
  let terminalModule = $derived(current === 'terminal' && settings?.terminal ? import('./Terminal.svelte') : null);
  let points = $derived([...recorded, ...recent.filter((p) => p.time > (recorded.at(-1)?.time ?? 0))]);
  let section = $derived(sections.find((item) => item.slug === current));
  let status = $derived(!connected ? 'Disconnected' : metrics?.available ? 'Host online' : 'Collector offline');

  function changeSection(slug: string, event: MouseEvent | undefined = undefined) {
    if (event && (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0)) return;
    event?.preventDefault();
    if (slug === current) return;
    actionFocus = null;
    history.pushState({}, '', slug === 'overview' ? '/' : '/' + slug);
    current = slug;
    window.scrollTo(0, 0);
    void tick().then(() => main?.focus({ preventScroll: true }));
  }
  function navigateWithKeyboard(event: KeyboardEvent) {
    const activeLink = event.currentTarget as HTMLAnchorElement;
    const nav = activeLink.closest('nav');
    if (!nav) return;
    const links = [...nav.querySelectorAll('a')];
    const currentIndex = links.indexOf(activeLink);
    if (currentIndex < 0) return;
    const last = links.length - 1;
    const next = event.key === 'ArrowRight' ? (currentIndex + 1) % links.length :
      event.key === 'ArrowLeft' ? (currentIndex + last) % links.length :
      event.key === 'Home' ? 0 : event.key === 'End' ? last : -1;
    if (next < 0) return;
    event.preventDefault();
    links[next].focus();
  }
  function openAction(id: number) { changeSection('actions'); actionFocus = id; }

  function collect(next: Metrics) {
    metrics = next;
    if (!next.available || !next.host) return;
    const h = next.host;
    const point: Point = { time: h.time, cpu: h.cpu, ram: ratio(h.ramUsed, h.ramTotal), temperature: h.temperature, rx: h.rx, tx: h.tx, read: h.read, write: h.write };
    if (recent.at(-1)?.time !== point.time) recent = [...recent.slice(-119), point];
  }
  async function loadHistory(selected: string) {
    const generation = ++historyGeneration;
    try {
      const history = await api<Point[]>('metrics/history?range=' + selected);
      if (generation === historyGeneration) { recorded = history; historyError = ''; }
    } catch (err) { if (generation === historyGeneration && identity) historyError = message(err); }
  }
  function setRange(value: string) {
    if (value !== range) recorded = [];
    range = value;
    void loadHistory(value);
  }

  async function loadIntegrations() {
    try {
      const info = await api<Settings>('settings');
      if (!identity) return;
      settings = info;
      integrationsError = '';
      if (info.actions) await refreshPins();
    } catch (err) { if (identity) integrationsError = message(err); }
  }

  async function refreshPins() {
    try {
      const items = await api<Shortcut[]>('actions/shortcuts');
      if (identity) pinned = items.filter((item) => item.pinned);
    } catch { pinned = []; }
  }
  function startSession(value: Identity) {
    identity = value;
    authError = '';
    void loadIntegrations();
    void loadHistory(range);
    void api<Metrics>('metrics').then((next) => { if (identity) collect(next); }).catch(() => {});
    stream?.close();
    const source = new EventSource(endpoint('metrics/live'));
    stream = source;
    function refreshSession() {
      void api<Identity>('auth/session').then((updated) => {
        if (stream === source && identity?.user === updated.user) identity = updated;
      }).catch((err) => {
        if (stream === source && err instanceof APIError && err.status === 401) clearSession('Your session ended.');
      });
    }
    source.onopen = () => { connected = true; refreshSession(); };
    source.addEventListener('metrics', (event) => { if (identity) collect(JSON.parse(event.data) as Metrics); });
    source.onerror = () => {
      connected = false;
      refreshSession();
    };
  }
  function clearSession(text = '') {
    stream?.close(); stream = undefined;
    historyGeneration++;
    identity = null; settings = null; connected = false; metrics = null; recorded = []; recent = []; pinned = [];
    authError = text;
  }
  async function initial() {
    loading = true;
    try {
      const mode = await api<{ mode: string }>('auth/mode');
      authMode = mode.mode;
      try { startSession(await api<Identity>('auth/session')); }
      catch (err) { if (!(err instanceof APIError && err.status === 401)) throw err; }
    } catch (err) { authError = message(err); }
    finally { loading = false; }
  }
  async function signIn(event: SubmitEvent) {
    event.preventDefault();
    if (authBusy) return;
    authBusy = true; authError = '';
    try { startSession(await api<Identity>('auth/login', { method: 'POST', body: { user, password } })); }
    catch (err) { authError = message(err); }
    finally { password = ''; authBusy = false; }
  }
  async function logout() {
    if (!identity) return;
    try { await api('auth/logout', { method: 'POST', csrf: identity.csrf }); clearSession(); }
    catch (err) { authError = message(err); }
  }
  function sessionExpired() { clearSession('Your session ended.'); }
  function pop() { current = pathSection(); actionFocus = null; }

  onMount(() => {
    void initial();
    window.addEventListener('node-session-expired', sessionExpired);
    const timer = window.setInterval(() => { if (identity && current === 'overview') void loadHistory(range); }, 60000);
    return () => { window.removeEventListener('node-session-expired', sessionExpired); clearInterval(timer); stream?.close(); };
  });
</script>

<svelte:window onpopstate={pop} />

{#if !identity}
  <main class="login-screen">
    <div class="login-shell">
      <div class="login-brand">NODE<span aria-hidden="true">_</span></div>
      <div class="panel login-panel">
        <div class="panel-body">
          <h1>Sign in</h1>
          {#if authError}<div class="notice warning" role="alert"><TriangleAlert size={15}/> {authError}</div>{/if}
          {#if loading}<p role="status">Checking session…</p>
          {:else if authMode === 'cloudflare'}
            <p>Authenticate with your authorized Cloudflare Access account.</p>
            <button class="button primary full" onclick={() => location.reload()}>Retry Cloudflare session <ArrowRight size={16}/></button>
          {:else if authMode === 'local'}
            <form class="form-grid" onsubmit={signIn}>
              <label>Username<input name="username" autocomplete="username" bind:value={user} required maxlength="96"/></label>
              <label>Password<input name="password" type="password" autocomplete="current-password" bind:value={password} required maxlength="1024"/></label>
              <button class="button primary full" disabled={authBusy}>{authBusy ? 'Signing in…' : 'Sign in'} <ArrowRight size={16}/></button>
            </form>
          {:else}<button class="button" onclick={initial}>Retry connection</button>{/if}
        </div>
      </div>
    </div>
  </main>
{:else}
  <a href="#content" class="skip-link">Skip to content</a>
  <div class="app-shell">
    <header class="console-header">
      <div class="console-identity">
        <a class="brand" href="/" onclick={(event) => changeSection('overview', event)} aria-label="NODE overview">NODE<span aria-hidden="true">_</span></a>
        <div class="connection" class:online={metrics?.available && connected} role="status">
          <i aria-hidden="true"></i><span class="top-host" title={metrics?.host?.hostname}>{metrics?.host?.hostname || 'Linux host'}</span><span>{status}</span>
        </div>
      </div>
      <nav class="console-nav" aria-label="Main navigation">
        {#each sections as item (item.slug)}
          <a href={item.slug === 'overview' ? '/' : '/' + item.slug} aria-current={current === item.slug ? 'page' : undefined} onkeydown={navigateWithKeyboard} onclick={(event) => changeSection(item.slug, event)}>{item.label}</a>
        {/each}
      </nav>
    </header>
      <main class="main-content" id="content" tabindex="-1" bind:this={main}>
        {#if authError}<div class="notice warning" role="alert">{authError}</div>{/if}
        {#if current === 'overview'}
          {#if historyError}<div class="notice warning" role="alert">{historyError}</div>{/if}
          <Overview {metrics} {points} {range} {setRange} navigate={changeSection} {pinned} {openAction}/>
        {:else if current === 'storage'}<Storage {metrics}/>
        {:else if current === 'containers'}<Containers csrf={identity.csrf} canManage={settings?.dockerWrites ?? false}/>
        {:else if current === 'actions' || current === 'terminal'}
          {#if settings && (current === 'actions' ? settings.actions : settings.terminal)}
            {#if current === 'actions'}<Actions csrf={identity.csrf} focus={actionFocus} onChange={refreshPins}/>
            {:else if terminalModule}
              {#await terminalModule}<div class="empty">Loading terminal…</div>
              {:then { default: TerminalPage }}<TerminalPage csrf={identity.csrf}/>
              {:catch err}<div class="notice warning" role="alert">{message(err)}</div>{/await}
            {/if}
          {:else}
            <div class="page-heading"><div><div class="eyebrow">{current === 'actions' ? 'AUTOMATION' : 'REMOTE ACCESS'}</div><h1>{section?.label}</h1></div></div>
            <section class="panel"><div class="empty">{integrationsError || (settings ? (current === 'actions' ? 'Custom actions are disabled. Enable them in NODE’s server configuration.' : 'SSH terminal is disabled. Configure a verified SSH target and enable it on the server.') : 'Checking server configuration…')}{#if integrationsError}<button class="button" onclick={loadIntegrations}>Retry</button>{/if}</div></section>
          {/if}
        {:else}<SettingsPage {identity} onLogout={logout}/>{/if}
        {#if current === 'overview' && metrics?.host}<footer class="telemetry-footer">Last host sample <span>{timestamp(metrics.host.time)}</span></footer>{/if}
    </main>
  </div>
{/if}
