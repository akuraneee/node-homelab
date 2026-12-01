import {byID, node, notice, setStatus, setTime} from './shared.js';

const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
const capacity = (bytes) => {
  let unit = 0;
  while (bytes >= 1024 && unit < units.length - 1) {
    bytes /= 1024;
    unit++;
  }
  return bytes.toLocaleString('en', {maximumFractionDigits: 1}) + ' ' + units[unit];
};
const percent = new Intl.NumberFormat('en', {style: 'percent', maximumFractionDigits: 1});

function filesystemRow(fs) {
  const row = node('li');
  row.append(node('span', 'row-name mono', fs.mount),
    node('span', 'row-secondary mono', fs.source + ' · ' + fs.type));
  if (!fs.usage) {
    row.append(node('span', 'row-secondary', 'Usage unavailable'));
    return row;
  }
  const {used, total, available} = fs.usage;
  const fraction = used / total;
  const meter = node('meter', 'storage-meter');
  meter.max = 1;
  meter.value = fraction;
  meter.setAttribute('aria-label', 'Space used on ' + fs.mount);
  const figures = node('div', 'storage-line row-secondary mono');
  figures.append(node('span', '', capacity(used) + ' of ' + capacity(total) + ' used'),
    node('span', '', capacity(available) + ' available'));
  row.append(meter, figures);
  return row;
}

function diskRow(disk) {
  const row = node('li');
  const heading = node('div', 'storage-line mono');
  heading.append(node('span', 'row-name', '/dev/' + disk.name),
    node('span', 'row-secondary', disk.size == null ? 'Capacity unavailable' : capacity(disk.size)));
  row.append(heading);
  if (disk.model) row.append(node('span', 'row-secondary', disk.model));
  return row;
}

const raidHealth = {
  healthy: ['Healthy', 'good'],
  degraded: ['Degraded', 'bad'],
  failed: ['Failed', 'bad'],
  inactive: ['Inactive', 'warn'],
  'read-only': ['Read-only', 'warn'],
  'write-blocked': ['Writes blocked', 'warn'],
};
const raidActions = {
  resync: 'Resyncing',
  recover: 'Rebuilding',
  check: 'Checking',
  repair: 'Repairing',
  reshape: 'Reshaping',
  frozen: 'Sync paused',
};

function raidRow(array) {
  const row = node('li');
  const heading = node('div', 'storage-line');
  const health = node('span');
  setStatus(health, ...(raidHealth[array.health] || ['Health unknown', 'neutral']));
  heading.append(node('span', 'row-name mono', '/dev/' + array.name), health);
  const details = [array.level?.toUpperCase(), array.arrayState].filter(Boolean);
  if (array.devices != null) details.push(array.devices + ' expected');
  if (array.degraded != null) details.push(array.degraded + ' missing');
  row.append(heading, node('span', 'row-secondary mono', details.join(' · ')));
  if (array.syncAction && array.syncAction !== 'idle') {
    const sync = node('div', 'raid-sync');
    const label = raidActions[array.syncAction] || array.syncAction;
    const progress = array.progress;
    sync.append(node('span', 'row-secondary mono', progress == null ? label : label + ' · ' + percent.format(progress)));
    if (progress != null) {
      const bar = node('progress', 'storage-meter');
      bar.max = 1;
      bar.value = progress;
      bar.setAttribute('aria-label', label + ' /dev/' + array.name);
      sync.append(bar);
    }
    row.append(sync);
  }
  if (array.members.length) {
    const members = array.members.map((member) => member.name + ' (' + (member.state || 'unknown') + ')');
    row.append(node('p', 'row-secondary mono raid-members', members.join(' · ')));
  }
  return row;
}

function setRows(id, items, render, empty, unavailable) {
  const list = byID(id);
  list.replaceChildren(...(items || []).map(render));
  list.hidden = !items?.length;
  notice(byID(id + '-empty'), items == null ? unavailable : items.length ? '' : empty);
}

let lastStorageAt;
export function updateStorage(view) {
  const latest = view?.latest;
  const stale = view?.state === 'stale';
  const status = byID('storage-status');
  status.hidden = !stale;
  if (stale) setStatus(status, 'Stale', 'warn');
  setTime(byID('storage-time'), latest?.at, true);
  notice(byID('storage-message'), latest ? '' :
    view?.state === 'initial' ? 'Collecting storage metrics…' : 'Storage metrics unavailable.');
  byID('storage-details').hidden = !latest;
  if (latest?.at === lastStorageAt) return;
  lastStorageAt = latest?.at;
  if (!latest) return;
  setRows('filesystems', latest.filesystems, filesystemRow, 'No mounted filesystems found.', 'Mount information unavailable.');
  setRows('disks', latest.disks, diskRow, 'No disks found.', 'Disk information unavailable.');
  setRows('raid', latest.raid, raidRow, 'No Linux MD arrays found.', 'RAID information unavailable.');
}
