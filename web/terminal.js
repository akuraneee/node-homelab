import {byID, setStatus} from './shared.js';

const connect = byID('terminal-connect');
const disconnect = byID('terminal-disconnect');
const screen = byID('terminal-screen');
const area = byID('terminal-area');
const stateLabel = byID('terminal-state');
const encoder = new TextEncoder();
let terminal;
let fit;
let socket;
let active = false;
let shellReady = false;
let visible = false;
let frame;
let lastSize;

const labels = {
  connecting: ['Connecting', 'warn'],
  connected: ['Connected', 'good'],
  disconnected: ['Disconnected', 'neutral'],
  error: ['Connection error', 'bad'],
};

function state(name, message = '') {
  const [label, tone] = labels[name];
  setStatus(stateLabel, message ? label + ' · ' + message : label, tone);
  active = name === 'connecting' || name === 'connected';
  shellReady = name === 'connected';
  connect.hidden = active;
  disconnect.hidden = !active;
  byID('terminal-help').hidden = !active;
  document.body.classList.toggle('terminal-active', active && visible);
  if (!active && visible && screen.contains(document.activeElement)) connect.focus();
}

function adjust() {
  cancelAnimationFrame(frame);
  frame = requestAnimationFrame(() => {
    if (!terminal || !visible || screen.hidden) return;
    fit.fit();
    const size = {cols: terminal.cols, rows: terminal.rows};
    if (socket?.readyState === WebSocket.OPEN &&
      (lastSize?.cols !== size.cols || lastSize?.rows !== size.rows)) {
      lastSize = size;
      socket.send(JSON.stringify(size));
    }
  });
}

function updateViewport() {
  const height = window.visualViewport?.height || window.innerHeight;
  document.documentElement.style.setProperty('--viewport-height', Math.round(height) + 'px');
  adjust();
}

function send(bytes) {
  if (shellReady && socket?.readyState === WebSocket.OPEN) {
    for (let offset = 0; offset < bytes.length; offset += 16384) {
      socket.send(bytes.subarray(offset, offset + 16384));
    }
  }
}

function create() {
  const theme = getComputedStyle(screen);
  terminal = new window.Terminal({
    fontFamily: '"IBM Plex Mono", ui-monospace, monospace',
    fontSize: 13,
    screenReaderMode: true,
    scrollback: 2500,
    theme: {
      background: theme.getPropertyValue('--bg').trim(),
      foreground: theme.getPropertyValue('--ink').trim(),
      cursor: theme.getPropertyValue('--focus').trim(),
      selectionBackground: theme.getPropertyValue('--selection').trim(),
    },
  });
  fit = new window.FitAddon.FitAddon();
  terminal.loadAddon(fit);
  terminal.open(screen);
  terminal.textarea.setAttribute('aria-label', 'Terminal input. Press Control, Shift, and F2 to move focus to Disconnect.');
  terminal.attachCustomKeyEventHandler((event) => {
    if (event.type === 'keydown' && event.ctrlKey && event.shiftKey && event.key === 'F2' && active) {
      event.preventDefault();
      disconnect.focus();
      return false;
    }
    return true;
  });
  terminal.onData((data) => send(encoder.encode(data)));
  terminal.onBinary((data) => send(Uint8Array.from(data, (character) => character.charCodeAt(0))));
  new ResizeObserver(adjust).observe(area);
  window.visualViewport?.addEventListener('resize', updateViewport);
  window.addEventListener('resize', updateViewport);
  updateViewport();
}

function connectTerminal() {
  state('connecting');
  byID('terminal-placeholder').hidden = true;
  screen.hidden = false;
  try {
    if (!terminal) create();
    terminal.reset();
    terminal.clear();
    fit.fit();
    lastSize = {cols: terminal.cols, rows: terminal.rows};
    const url = new URL('/api/terminal', location.href);
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
    url.search = new URLSearchParams(lastSize);
    const connection = new WebSocket(url);
    socket = connection;
    connection.binaryType = 'arraybuffer';
    connection.onmessage = (event) => {
      if (socket !== connection) return;
      if (typeof event.data !== 'string') {
        terminal.write(new Uint8Array(event.data));
        return;
      }
      const update = JSON.parse(event.data);
      state(update.state, update.message);
      if (update.state === 'connected' && visible) {
        adjust();
        terminal.focus();
      }
    };
    connection.onclose = () => {
      if (socket !== connection) return;
      socket = undefined;
      if (active) {
        state(shellReady ? 'disconnected' : 'error', 'The connection closed.');
      }
    };
    connection.onerror = () => {
      if (socket === connection) state('error', 'Could not open the terminal connection.');
    };
  } catch {
    state('error', 'Could not initialize the terminal.');
    if (!terminal) {
      screen.hidden = true;
      byID('terminal-placeholder').hidden = false;
    }
  }
}

function disconnectTerminal() {
  socket?.close();
  socket = undefined;
  state('disconnected');
}

connect.addEventListener('click', connectTerminal);
disconnect.addEventListener('click', () => {
  disconnectTerminal();
  connect.focus();
});
window.addEventListener('pagehide', disconnectTerminal);

export function showTerminal(shown) {
  visible = shown;
  document.body.classList.toggle('terminal-active', active && visible);
  if (visible) adjust();
}
