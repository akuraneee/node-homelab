import {byID, clockTime, dateTime, duration, setStatus, setTime, text} from './shared.js';
import {updateStorage} from './storage.js';

const windowMS = 15 * 60 * 1000;
const gib = 2 ** 30;
const fixed = (value) => value.toLocaleString('en', {minimumFractionDigits: 1, maximumFractionDigits: 1});
const speed = (value) => {
  if (value == null) return '—';
  if (value >= 1024 ** 3) return fixed(value / 1024 ** 3) + ' GiB/s';
  if (value >= 1024 ** 2) return fixed(value / 1024 ** 2) + ' MiB/s';
  if (value >= 1024) return fixed(value / 1024) + ' KiB/s';
  return Math.round(value) + ' B/s';
};

const dimensions = {
  cpu: {series: [(s) => s.cpu], format: (s) => fixed(s.cpu) + '%', label: 'CPU'},
  ram: {series: [(s) => 100 * s.ramUsed / s.ramTotal], format: (s) => fixed(s.ramUsed / gib) + ' GiB used', label: 'Memory'},
  disk: {series: [(s) => 100 * s.diskUsed / s.diskTotal], format: (s) => fixed(s.diskUsed / gib) + ' GiB used', label: 'Root filesystem'},
  network: {series: [(s) => s.rx, (s) => s.tx], format: (s) => 'RX ' + speed(s.rx) + ', TX ' + speed(s.tx), label: 'Network'},
};

class Chart {
  constructor(card) {
    this.canvas = card.querySelector('canvas');
    this.tooltip = card.querySelector('.chart-tooltip');
    this.placeholder = card.querySelector('.chart-empty');
    this.config = dimensions[card.dataset.metric];
    this.samples = [];
    this.active = undefined;
    this.canvas.addEventListener('pointermove', (event) => {
      const current = this.canvas.getBoundingClientRect();
      const position = (event.clientX - current.left) / current.width;
      const at = this.end - (1 - position) * windowMS;
      const closest = this.samples.reduce((winner, sample) => (
        !winner || Math.abs(Date.parse(sample.at) - at) < Math.abs(Date.parse(winner.at) - at) ? sample : winner
      ), null);
      if (closest) this.inspect(closest.at);
    });
    this.canvas.addEventListener('pointerleave', () => {
      if (document.activeElement !== this.canvas) this.inspect(undefined);
    });
    this.canvas.addEventListener('focus', () => this.inspect(this.active || this.samples.at(-1)?.at));
    this.canvas.addEventListener('blur', () => this.inspect(undefined));
    this.canvas.addEventListener('keydown', (event) => {
      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key) || !this.samples.length) return;
      event.preventDefault();
      const index = this.samples.findIndex((sample) => sample.at === this.active);
      const last = this.samples.length - 1;
      const next = {ArrowLeft: Math.max(0, index - 1), ArrowRight: Math.min(last, index + 1), Home: 0, End: last};
      this.inspect(this.samples[next[event.key]].at, true);
    });
    new ResizeObserver(() => this.draw()).observe(this.canvas);
  }

  update(history, state) {
    this.samples = history.filter((sample) => this.config.series.some((read) => read(sample) != null));
    this.end = Date.now();
    this.placeholder.hidden = this.samples.length > 0;
    this.canvas.tabIndex = this.samples.length ? 0 : -1;
    text(this.placeholder, state === 'unavailable' || state === 'stale' ? 'No data' : 'Collecting data');
    this.inspect(this.active);
  }

  inspect(at, announce = false) {
    const sample = this.samples.find((item) => item.at === at);
    this.active = sample?.at;
    const value = sample ? clockTime(sample.at) + ' · ' + this.config.format(sample) : '';
    this.tooltip.hidden = !value;
    text(this.tooltip, value);
    const latest = this.samples.at(-1);
    const summary = latest ? '. Latest: ' + this.config.format(latest) : '. No samples';
    this.canvas.setAttribute('aria-label', this.config.label + ' history for the last 15 minutes' + summary + '. Use the arrow keys to inspect samples.');
    if (announce && value) text(byID('announcer'), this.config.label + ' at ' + value);
    this.draw();
  }

  draw() {
    const canvas = this.canvas;
    const width = canvas.clientWidth;
    const height = canvas.clientHeight;
    if (!width || !height) return;
    const scale = window.devicePixelRatio || 1;
    canvas.width = Math.round(width * scale);
    canvas.height = Math.round(height * scale);
    const context = canvas.getContext('2d');
    context.scale(scale, scale);

    const theme = getComputedStyle(canvas);
    context.strokeStyle = theme.getPropertyValue('--line').trim();
    context.lineWidth = 1;
    context.beginPath();
    for (const fraction of [0, 0.5, 1]) {
      const y = Math.min(height - 0.5, Math.floor(height * fraction) + 0.5);
      context.moveTo(0, y);
      context.lineTo(width, y);
    }
    context.stroke();
    if (!this.samples.length) return;

    const network = this.config === dimensions.network;
    const top = network ? Math.max(1, ...this.samples.flatMap((sample) => [sample.rx || 0, sample.tx || 0])) : 100;
    const x = (time) => 1 + (width - 2) * (1 - (this.end - Date.parse(time)) / windowMS);
    const y = (value) => height - 2 - (height - 4) * Math.max(0, Math.min(1, value / top));
    this.config.series.forEach((read, index) => {
      let previous = 0;
      context.strokeStyle = theme.getPropertyValue(index ? '--muted' : '--ink').trim();
      context.fillStyle = context.strokeStyle;
      context.lineWidth = 1.4;
      context.setLineDash(index ? [4, 3] : []);
      context.beginPath();
      for (const sample of this.samples) {
        const value = read(sample);
        const timestamp = Date.parse(sample.at);
        if (value == null) {
          previous = 0;
          continue;
        }
        const px = x(sample.at);
        const py = y(value);
        if (timestamp - previous > 12000) {
          context.moveTo(px, py);
          context.fillRect(px - 1, py - 1, 2, 2);
        } else {
          context.lineTo(px, py);
        }
        previous = timestamp;
      }
      context.stroke();
    });
    if (this.active) {
      context.setLineDash([]);
      context.strokeStyle = theme.getPropertyValue('--focus').trim();
      context.beginPath();
      context.moveTo(x(this.active), 0);
      context.lineTo(x(this.active), height);
      context.stroke();
    }
  }
}

const cards = Object.fromEntries([...document.querySelectorAll('[data-metric]')].map((card) => (
  [card.dataset.metric, {card, chart: new Chart(card)}]
)));
const states = {
  initial: ['Checking host', 'neutral'],
  unavailable: ['Unavailable', 'bad'],
  stale: ['Stale', 'warn'],
  online: ['Online', 'good'],
};

function setTotals(name, used, total) {
  const card = cards[name].card;
  text(card.querySelector('[data-value]'), used == null ? '—' : fixed(used / gib));
  text(card.querySelector('[data-extra]'), total == null ? '' : 'of ' + fixed(total / gib) + ' GiB');
}

export function updateOverview(view) {
  const [label, tone] = states[view.state] || states.unavailable;
  setStatus(byID('host-status'), label, tone);
  const sample = view.latest;
  setTime(byID('header-time'), sample?.at, true);
  text(byID('sample-time'), sample ? dateTime(sample.at) : '—');
  if (sample) byID('sample-time').dateTime = sample.at;
  const canRetry = ['stale', 'unavailable'].some((state) => state === view.state || state === view.storage?.state);
  byID('refresh-metrics').hidden = !canRetry;
  byID('overview-loading').hidden = view.state !== 'initial';
  text(byID('uptime'), sample ? 'Uptime ' + duration(sample.uptime) : 'Uptime —');
  text(cards.cpu.card.querySelector('[data-value]'), sample?.cpu == null ? '—' : fixed(sample.cpu));
  setTotals('ram', sample?.ramUsed, sample?.ramTotal);
  setTotals('disk', sample?.diskUsed, sample?.diskTotal);
  text(cards.network.card.querySelector('[data-rx]'), speed(sample?.rx));
  text(cards.network.card.querySelector('[data-tx]'), speed(sample?.tx));
  text(byID('network-interface'), sample?.interface || 'Throughput');
  for (const [name, item] of Object.entries(cards)) {
    const state = name === 'network' && sample && !sample.interface ? 'unavailable' : view.state;
    item.chart.update(view.history, state);
  }
  updateStorage(view.storage);
}
