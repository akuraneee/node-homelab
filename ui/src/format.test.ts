import test from 'node:test';
import assert from 'node:assert/strict';
import { bytes, duration, percent, ratio, temperature, throughput } from './format.ts';

test('renders real zero values and missing data distinctly', () => {
  assert.equal(bytes(0), '0 B');
  assert.equal(bytes(undefined), '—');
  assert.equal(throughput(1024), '1.0 KiB/s');
  assert.equal(percent(0, 1), '0.0%');
  assert.equal(temperature(null), '—');
  assert.equal(temperature(0), '0 °C');
});

test('percentages and uptime handle invalid counter data', () => {
  assert.equal(ratio(50, 100), 50);
  assert.equal(ratio(0, 0), null);
  assert.equal(ratio(150, 100), 100);
  assert.equal(duration(90061), '1d 1h');
  assert.equal(duration(-8), '—');
});
