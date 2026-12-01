import {byID, fromBase64, node, notice, runDuration, runStatus, setTime, text, toBase64} from './shared.js';

const actionDialog = byID('action-dialog');
const deleteDialog = byID('delete-dialog');
const form = byID('action-form');
const upload = byID('upload');
const script = form.elements.script;
const limit = 512 * 1024;
const encoder = new TextEncoder();
const utf8 = new TextDecoder('utf-8', {fatal: true, ignoreBOM: true});
let currentID;
let deletingID;
let rawText = '';
let originalBytes = null;
let editorRevision = 0;
const normalize = (value) => value.replace(/\r\n?/g, '\n');

// A textarea exposes LF regardless of the source. Keep a raw copy and map
// textarea offsets back to it so unchanged line endings survive edits.
function rawOffset(value, offset) {
  let index = 0;
  for (let count = 0; count < offset && index < value.length; count++, index++) {
    if (value[index] === '\r' && value[index + 1] === '\n') index++;
  }
  return index;
}

function applyEdit(start, end, replacement) {
  const rawStart = rawOffset(rawText, start);
  rawText = rawText.slice(0, rawStart) + replacement + rawText.slice(rawOffset(rawText, end));
  originalBytes = null;
  editorRevision++;
  notice(byID('upload-info'), '');
  const display = normalize(rawText);
  if (script.value !== display) {
    const caret = normalize(rawText.slice(0, rawStart + replacement.length)).length;
    script.value = display;
    script.setSelectionRange(caret, caret);
  }
}

function replaceEditor(bytes, message = '') {
  rawText = '';
  originalBytes = bytes;
  script.readOnly = false;
  try {
    if (bytes) rawText = utf8.decode(bytes);
  } catch {
    script.readOnly = true;
    message = 'This file contains non-UTF-8 bytes and is saved as uploaded. Upload another file to replace it.';
  }
  script.value = rawText;
  notice(byID('upload-info'), message);
}

script.addEventListener('paste', (event) => {
  if (script.readOnly || !event.clipboardData?.types.includes('text/plain')) return;
  event.preventDefault();
  const pasted = event.clipboardData.getData('text/plain');
  const start = script.selectionStart;
  const end = script.selectionEnd;
  applyEdit(start, end, pasted);
});

script.addEventListener('input', () => {
  const previous = normalize(rawText);
  const next = script.value;
  let left = 0;
  while (left < previous.length && left < next.length && previous[left] === next[left]) left++;
  let right = 0;
  while (right < previous.length - left && right < next.length - left &&
    previous[previous.length - 1 - right] === next[next.length - 1 - right]) right++;
  applyEdit(left, previous.length - right, next.slice(left, next.length - right));
});

function updateSource() {
  const content = form.elements.source.value === 'content';
  byID('path-field').hidden = content;
  byID('content-field').hidden = !content;
}

for (const radio of form.querySelectorAll('[name="source"]')) radio.addEventListener('change', updateSource);
byID('upload-button').addEventListener('click', () => upload.click());
upload.addEventListener('change', async () => {
  const file = upload.files[0];
  const revision = ++editorRevision;
  upload.value = '';
  if (!file) return;
  if (!file.name.toLowerCase().endsWith('.sh') || !file.size || file.size > limit) {
    notice(byID('action-error'), 'Choose a .sh file between 1 byte and 512 KiB.');
    return;
  }
  try {
    const bytes = new Uint8Array(await file.arrayBuffer());
    if (revision !== editorRevision || !actionDialog.open) return;
    replaceEditor(bytes, file.name + ' · ' + bytes.length.toLocaleString('en') + ' bytes');
    notice(byID('action-error'), '');
  } catch {
    notice(byID('action-error'), 'Could not read the file.');
  }
});

for (const dialog of [actionDialog, deleteDialog]) {
  dialog.querySelectorAll('[data-close]').forEach((button) => (
    button.addEventListener('click', () => dialog.close())
  ));
}

function showEditor(item = {}) {
  currentID = item.id;
  editorRevision++;
  form.reset();
  text(byID('action-title'), currentID ? 'Edit action' : 'New action');
  form.elements.name.value = item.name || '';
  form.elements.description.value = item.description || '';
  form.elements.source.value = item.source || 'path';
  form.elements.path.value = item.path || '';
  form.elements.pinned.checked = !!item.pinned;
  replaceEditor(item.contents ? fromBase64(item.contents) : null);
  updateSource();
  notice(byID('action-error'), '');
  actionDialog.showModal();
  form.elements.name.focus();
}

function showDelete(item) {
  deletingID = item.id;
  text(byID('delete-message'), 'Delete “' + item.name + '”? Its previous runs stay in history.');
  notice(byID('delete-error'), '');
  deleteDialog.showModal();
}

function button(label, type = '') {
  const element = node('button', type, label);
  element.type = 'button';
  return element;
}

function updateRows(container, items, makeRow, updateRow) {
  const existing = new Map([...container.children].map((child) => [child.dataset.id, child]));
  for (const [index, item] of items.entries()) {
    const row = existing.get(item.id) || makeRow();
    row.dataset.id = item.id;
    updateRow(row, item);
    if (row !== container.children[index]) container.insertBefore(row, container.children[index] || null);
    existing.delete(item.id);
  }
  for (const row of existing.values()) row.remove();
}

export function setupActions(api, navigate, refresh, reportError) {
  const edit = async (item) => {
    try {
      showEditor(await api('/api/actions/' + item.id));
    } catch (error) {
      reportError(error);
    }
  };
  const run = async (item) => {
    const from = location.pathname;
    try {
      const info = await api('/api/actions/' + item.id + '/run', {method: 'POST'});
      if (location.pathname === from) navigate('/scripts/runs/' + info.id);
    } catch (error) {
      reportError(error);
    }
  };

  function makeActionRow(pinned) {
    const row = node('div', 'row');
    const details = node('div');
    const name = node('span', 'row-name');
    const secondary = node('span', 'row-secondary');
    details.append(name, secondary);
    const statusBox = node('div', 'row-status');
    const status = node('span', 'status');
    const timestamp = node('time', 'mono muted');
    statusBox.append(status, timestamp);
    const buttons = node('div', 'row-buttons');
    const runButton = button('Run', 'primary');
    if (!pinned) {
      const editButton = button('Edit', 'subtle');
      const deleteButton = button('Delete', 'subtle');
      editButton.addEventListener('click', () => edit(row.item));
      deleteButton.addEventListener('click', () => showDelete(row.item));
      row.edit = editButton;
      row.removeAction = deleteButton;
      buttons.append(editButton, deleteButton);
    }
    runButton.addEventListener('click', () => run(row.item));
    buttons.append(runButton);
    row.append(details, statusBox, buttons);
    Object.assign(row, {name, secondary, status, timestamp, runButton});
    return row;
  }

  function updateActionRow(row, item) {
    row.item = item;
    text(row.name, item.name);
    text(row.secondary, item.description);
    row.secondary.hidden = !item.description;
    setTime(row.timestamp, item.lastRun?.started);
    runStatus(row.status, item.lastRun);
    const running = item.lastRun?.status === 'running';
    const label = running ? 'Open run' : 'Run';
    text(row.runButton, label);
    row.runButton.setAttribute('aria-label', label + ' — ' + item.name);
    if (row.edit) {
      row.edit.setAttribute('aria-label', 'Edit — ' + item.name);
      row.removeAction.setAttribute('aria-label', 'Delete — ' + item.name);
    }
  }

  function makeHistoryRow() {
    const row = node('div', 'row history-row');
    const name = node('a', 'row-name');
    name.dataset.route = '';
    const statusBox = node('div', 'row-status');
    const status = node('span', 'status');
    const timestamp = node('time', 'mono muted');
    const duration = node('span', 'mono muted history-duration');
    statusBox.append(status, timestamp);
    row.append(name, statusBox, duration);
    Object.assign(row, {name, status, timestamp, duration});
    return row;
  }

  function updateHistoryRow(row, item) {
    text(row.name, item.actionName);
    row.name.href = '/scripts/runs/' + item.id;
    setTime(row.timestamp, item.started);
    runStatus(row.status, item);
    text(row.duration, runDuration(item) + (item.exitCode == null ? '' : ' · Exit ' + item.exitCode));
  }

  byID('new-action').addEventListener('click', () => showEditor());
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const id = currentID;
    const source = form.elements.source.value;
    const body = {
      name: form.elements.name.value,
      description: form.elements.description.value,
      source,
      pinned: form.elements.pinned.checked,
    };
    if (source === 'path') {
      body.path = form.elements.path.value;
    } else {
      const bytes = originalBytes || encoder.encode(rawText);
      if (!bytes.length || bytes.length > limit) {
        notice(byID('action-error'), 'Enter script contents of 1 byte to 512 KiB.');
        return;
      }
      body.contents = toBase64(bytes);
    }
    const save = form.querySelector('[type="submit"]');
    save.disabled = true;
    try {
      await api('/api/actions' + (id ? '/' + id : ''), {method: id ? 'PUT' : 'POST', body});
      actionDialog.close();
      text(byID('announcer'), id ? 'Action saved.' : 'Action created.');
      refresh();
    } catch (error) {
      notice(byID('action-error'), error.message);
    } finally {
      save.disabled = false;
    }
  });

  byID('delete-form').addEventListener('submit', async (event) => {
    event.preventDefault();
    const submit = event.currentTarget.querySelector('[type="submit"]');
    submit.disabled = true;
    try {
      await api('/api/actions/' + deletingID, {method: 'DELETE'});
      deleteDialog.close();
      byID('new-action').focus();
      text(byID('announcer'), 'Action deleted.');
      refresh();
    } catch (error) {
      notice(byID('delete-error'), error.message);
    } finally {
      submit.disabled = false;
    }
  });

  return {
    actions(items) {
      const pinned = items.filter((item) => item.pinned);
      updateRows(byID('actions'), items, () => makeActionRow(false), updateActionRow);
      updateRows(byID('pinned-actions'), pinned, () => makeActionRow(true), updateActionRow);
      notice(byID('actions-empty'), items.length ? '' : 'No saved actions. Create an action to run a Bash script.');
      notice(byID('pinned-empty'), pinned.length ? '' : 'No pinned actions. Pin an action in Scripts to show it here.');
    },
    history(items) {
      updateRows(byID('history'), items, makeHistoryRow, updateHistoryRow);
      notice(byID('history-empty'), items.length ? '' : 'No runs yet.');
    },
  };
}

export function watchRun(id, api) {
  let events;
  let disposed = false;
  let latest;
  const channels = ['stdout', 'stderr'].map((name) => ({
    name, area: byID(name), decoder: new TextDecoder('utf-8', {ignoreBOM: true}), offset: 0, value: '',
  }));
  function render(info) {
    const previous = latest?.status;
    latest = info;
    text(byID('run-title'), info.actionName);
    runStatus(byID('run-status'), info);
    text(byID('run-started'), new Date(info.started).toLocaleString('en', {dateStyle: 'medium', timeStyle: 'medium'}));
    text(byID('run-duration'), runDuration(info));
    text(byID('run-exit'), info.exitCode == null ? '—' : String(info.exitCode));
    notice(byID('run-message'), info.message || '');
    if (previous && previous !== info.status) text(byID('announcer'), byID('run-status').textContent);
  }
  function apply(channel, chunk, completed) {
    if (chunk.offset !== channel.offset) {
      channel.decoder = new TextDecoder('utf-8', {ignoreBOM: true});
      channel.value = '';
      channel.offset = chunk.offset;
      byID('output-truncated').hidden = false;
    }
    const bytes = fromBase64(chunk.data);
    channel.offset += bytes.length;
    channel.value += channel.decoder.decode(bytes, {stream: !completed});
    if (channel.value.length > 128 * 1024) {
      channel.value = channel.value.slice(-128 * 1024);
      byID('output-truncated').hidden = false;
    }
    const area = channel.area;
    const follow = area.scrollHeight - area.scrollTop - area.clientHeight <= 8;
    text(area, channel.value);
    if (follow) area.scrollTop = area.scrollHeight;
  }
  text(byID('run-title'), 'Run details');
  byID('run-status').className = 'status neutral';
  text(byID('run-status'), 'Loading');
  for (const field of ['started', 'duration', 'exit']) text(byID('run-' + field), '—');
  byID('output-truncated').hidden = true;
  notice(byID('run-message'), '');
  for (const channel of channels) text(channel.area, '');

  api('/api/runs/' + id).then((info) => {
    if (disposed) return;
    render(info);
    events = new EventSource('/api/runs/' + id + '/events');
    events.onmessage = (event) => {
      const update = JSON.parse(event.data);
      const completed = update.status !== 'running';
      for (const channel of channels) apply(channel, update[channel.name], completed);
      render(update);
      if (completed) events.close();
    };
    events.onerror = () => {
      notice(byID('run-message'), 'Output connection interrupted. Reconnecting…');
    };
  }).catch((error) => {
    if (!disposed) {
      text(byID('run-status'), 'Unavailable');
      notice(byID('run-message'), error.message);
    }
  });
  const timer = setInterval(() => {
    if (latest?.status === 'running') text(byID('run-duration'), runDuration(latest));
  }, 1000);
  return () => {
    disposed = true;
    clearInterval(timer);
    events?.close();
  };
}

byID('wrap-output').addEventListener('change', (event) => {
  for (const id of ['stdout', 'stderr']) byID(id).classList.toggle('wrap', event.target.checked);
});
