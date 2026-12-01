export const byID = (id) => document.getElementById(id);
export const text = (element, value) => {
  if (element.textContent !== value) element.textContent = value;
};

export function node(tag, className = '', value = '') {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (value) element.textContent = value;
  return element;
}

export function notice(element, message) {
  text(element, message);
  element.hidden = !message;
}

export function setStatus(element, label, tone = 'neutral') {
  text(element, label);
  element.className = 'status ' + tone;
}

const clock = new Intl.DateTimeFormat('en', {hour: 'numeric', minute: '2-digit', second: '2-digit'});
const calendar = new Intl.DateTimeFormat('en', {dateStyle: 'medium', timeStyle: 'medium'});
export const clockTime = (iso) => clock.format(new Date(iso));
export const dateTime = (iso) => calendar.format(new Date(iso));

export function setTime(element, iso, short = false) {
  text(element, iso ? (short ? clockTime(iso) : dateTime(iso)) : '');
  if (iso) {
    element.dateTime = iso;
    element.title = dateTime(iso);
  } else {
    element.removeAttribute('datetime');
    element.removeAttribute('title');
  }
}

export function duration(seconds) {
  const whole = Math.max(0, Math.floor(seconds));
  if (whole >= 86400) return Math.floor(whole / 86400) + 'd ' + Math.floor(whole / 3600) % 24 + 'h';
  if (whole >= 3600) return Math.floor(whole / 3600) + 'h ' + Math.floor(whole / 60) % 60 + 'm';
  if (whole >= 60) return Math.floor(whole / 60) + 'm ' + whole % 60 + 's';
  return whole + 's';
}

export function runDuration(run) {
  return duration(((run.ended ? new Date(run.ended) : Date.now()) - new Date(run.started)) / 1000);
}

const runStatuses = {
  running: ['Running', 'warn'],
  succeeded: ['Succeeded', 'good'],
  failed: ['Failed', 'bad'],
  start_error: ['Could not start', 'bad'],
  unknown: ['Result unknown', 'warn'],
};

export function runStatus(element, run) {
  const [label, tone] = runStatuses[run?.status] || ['Never run', 'neutral'];
  setStatus(element, label, tone);
}

export function fromBase64(value) {
  return Uint8Array.from(atob(value || ''), (character) => character.charCodeAt(0));
}

export function toBase64(bytes) {
  const parts = [];
  for (let offset = 0; offset < bytes.length; offset += 16384) {
    parts.push(String.fromCharCode(...bytes.subarray(offset, offset + 16384)));
  }
  return btoa(parts.join(''));
}
