<script lang="ts">
  import { onMount } from 'svelte';
  import { Fingerprint, RefreshCw, Server, Shield, TriangleAlert } from '@lucide/svelte';
  import { api, message } from './api';
  import { timestamp } from './format';
  import type { Audit, Identity, Settings } from './types';
  let { identity, onLogout }: { identity: Identity; onLogout: () => void } = $props();
  let info = $state<Settings>();
  let audit = $state<Audit[]>();
  let error = $state('');
  let busy = $state(false);
  async function load() {
    busy = true; error = '';
    try { [info, audit] = await Promise.all([api<Settings>('settings'), api<Audit[]>('audit')]); }
    catch (err) { error = message(err); }
    finally { busy = false; }
  }
  onMount(() => { void load(); });
</script>

<div class="page-heading"><div><div class="eyebrow">ADMINISTRATION</div><h1>Settings</h1><p>Authentication, integrations and audit history</p></div><button class="button" disabled={busy} onclick={load}><RefreshCw size={15}/> Refresh</button></div>
{#if error}<div class="notice warning" role="alert"><TriangleAlert size={15}/> {error}</div>{/if}
<div class="settings-grid section-spacing">
  <section class="panel">
    <div class="panel-heading"><span><Shield size={15}/> SESSION</span></div>
    <div class="panel-body">
      <dl class="detail-list"><div><dt>Identity</dt><dd>{identity.user}</dd></div><div><dt>Authentication</dt><dd>{info?.auth === 'cloudflare' ? 'Cloudflare Access' : info?.auth === 'local' ? 'Local account' : '—'}</dd></div><div><dt>Expires</dt><dd>{new Date(identity.expires).toLocaleString()}</dd></div></dl>
      {#if info?.auth === 'local'}<button class="button" onclick={onLogout}>Sign out</button>{:else if info?.auth === 'cloudflare'}<a class="button" href="/cdn-cgi/access/logout">Sign out of Cloudflare Access</a>{/if}
    </div>
  </section>
  <section class="panel">
    <div class="panel-heading"><span><Server size={15}/> INTEGRATIONS</span><span class="panel-meta">SERVER CONFIG</span></div>
    <dl class="detail-list panel-body">
      <div><dt>Host collector</dt><dd>{info ? (info.host ? 'Connected' : 'Unavailable') : '—'}</dd></div><div><dt>Docker bridge</dt><dd>{info ? (info.docker ? 'Connected' : 'Unavailable') : '—'}</dd></div>
      <div><dt>Docker lifecycle controls</dt><dd>{info ? (info.dockerWrites ? 'Label opt-in' : 'Disabled') : '—'}</dd></div><div><dt>Custom actions</dt><dd>{info ? (info.actions ? 'Enabled' : 'Disabled') : '—'}</dd></div>
      <div><dt>SSH terminal</dt><dd>{info ? (info.terminal ? 'Enabled' : 'Disabled') : '—'}</dd></div><div><dt>Metric retention</dt><dd>{info ? info.retention + ' days' : '—'}</dd></div>
    </dl>
  </section>
</div>
<section class="panel">
  <div class="panel-heading"><span><Fingerprint size={15}/> ADMINISTRATIVE AUDIT</span><span class="panel-meta">LAST 200 EVENTS</span></div>
  {#if audit?.length}
    <div class="table-scroll"><table><thead><tr><th>Time</th><th>Identity</th><th>Operation</th><th>Target</th><th>Result</th></tr></thead><tbody>{#each audit as entry}<tr><td>{timestamp(entry.time)}</td><td>{entry.actor}</td><th scope="row">{entry.action}</th><td class="audit-target" title={entry.target}>{entry.target || '—'}</td><td>{entry.result}</td></tr>{/each}</tbody></table></div>
  {:else}<div class="empty">{audit ? 'No audit events yet.' : (error ? 'Audit history unavailable.' : 'Loading audit history…')}</div>{/if}
</section>
