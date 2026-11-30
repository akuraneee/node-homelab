export function bytes(value: number | null | undefined, digits = 1): string {
  if (value == null || !Number.isFinite(value) || value < 0) return '—';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let index = 0;
  while (value >= 1024 && index < units.length - 1) { value /= 1024; index++; }
  return value.toFixed(index === 0 ? 0 : digits) + ' ' + units[index];
}
export function throughput(value: number | null | undefined): string {
  return value == null ? '—' : bytes(value) + '/s';
}
export function percent(value: number | null | undefined, digits = 0): string {
  return value == null || !Number.isFinite(value) ? '—' : value.toFixed(digits) + '%';
}
export function ratio(used: number | null | undefined, total: number | null | undefined): number | null {
  if (used == null || total == null || total <= 0) return null;
  return Math.max(0, Math.min(100, 100 * used / total));
}
export function duration(value: number | null | undefined): string {
  if (value == null || !Number.isFinite(value) || value < 0) return '—';
  const days = Math.floor(value / 86400);
  const hours = Math.floor(value / 3600) % 24;
  const minutes = Math.floor(value / 60) % 60;
  if (days) return days + 'd ' + hours + 'h';
  if (hours) return hours + 'h ' + minutes + 'm';
  return minutes ? minutes + 'm' : Math.floor(value) + 's';
}
export function timestamp(value: number | null | undefined): string {
  return value == null ? '—' : new Date(value * 1000).toLocaleString(undefined, { month: 'short', day: '2-digit', hour: '2-digit', minute: '2-digit' });
}
export function temperature(value: number | null | undefined): string {
  return value == null ? '—' : value.toFixed(0) + ' °C';
}
