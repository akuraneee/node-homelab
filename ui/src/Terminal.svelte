<script lang="ts">
  import { onMount } from 'svelte';
  import { Plus, TerminalSquare, TriangleAlert, X } from '@lucide/svelte';
  import { api, message } from './api';
  import TerminalPane from './TerminalPane.svelte';
  import type { Target } from './types';
  let { csrf }: { csrf: string } = $props();
  let hosts = $state<Target[] | null>(null);
  let error = $state('');
  let tabs = $state([1]);
  let active = $state(1);
  let nextID = 2;

  onMount(() => {
    const abort = new AbortController();
    void api<Target[]>('terminal/hosts', { signal: abort.signal }).then((data) => { hosts = data; }).catch((err) => {
      if (!abort.signal.aborted) error = message(err);
    });
    return () => abort.abort();
  });
  function add() { if (tabs.length < 4) { active = nextID++; tabs = [...tabs, active]; } }
  function remove(key: number) {
    tabs = tabs.filter((id) => id !== key);
    if (active === key) active = tabs.at(-1) ?? 0;
    if (!tabs.length) add();
  }
</script>

<div class="page-heading"><div><div class="eyebrow">REMOTE ACCESS</div><h1>Terminal</h1><p>Interactive SSH sessions</p></div></div>
{#if error}<div class="notice warning" role="alert"><TriangleAlert size={15}/> {error}</div>
{:else if hosts?.length}
  <section class="panel terminal-panel">
    <div class="panel-heading"><span><TerminalSquare size={15}/> SSH CONSOLE</span><span class="panel-meta">{tabs.length} / 4 TABS</span></div>
    <div class="terminal-tabs" aria-label="Shell tabs">
      {#each tabs as id (id)}<div class="terminal-tab" class:active={active === id}><button class="text-button" aria-pressed={active === id} onclick={() => active = id}>Session {id}</button><button class="icon-button" aria-label={'Close session ' + id} onclick={() => remove(id)}><X size={13}/></button></div>{/each}
      <button class="icon-button" aria-label="New terminal tab" disabled={tabs.length >= 4} onclick={add}><Plus size={16}/></button>
    </div>
    {#each tabs as id (id)}<TerminalPane {csrf} targets={hosts} visible={active === id}/>{/each}
  </section>
{:else}<section class="panel"><div class="empty">{hosts ? 'No SSH targets are configured.' : 'Loading SSH targets…'}</div></section>{/if}
