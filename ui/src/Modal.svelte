<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import { X } from '@lucide/svelte';
  let { title, onclose, children }: { title: string; onclose: () => void; children: Snippet } = $props();
  let element: HTMLDialogElement;
  onMount(() => { element.showModal(); });
</script>

<dialog bind:this={element} oncancel={(event) => { event.preventDefault(); onclose(); }} aria-label={title}>
  <div class="panel-heading"><span>{title}</span><button class="icon-button" type="button" aria-label="Close dialog" onclick={onclose}><X size={16}/></button></div>
  <div class="panel-body">{@render children()}</div>
</dialog>
