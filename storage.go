package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const storageInterval = 15 * time.Second

// Keep mount table escapes on the wire. Decode only the path passed to stat on the host.
const storageCommand = `export LC_ALL=C
read_value() {
  value=
  IFS= read -r value 2>/dev/null < "$1"
  printf '%s' "$value"
}
if [ -r /sys/block ] && [ -x /sys/block ]; then
  printf 'block\n'
  for disk in /sys/block/*; do
    name=${disk##*/}
    if [ -d "$disk/md" ]; then
      md=$disk/md
      printf 'raid\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$name" \
        "$(read_value "$md/level")" "$(read_value "$md/array_state")" \
        "$(read_value "$md/raid_disks")" "$(read_value "$md/degraded")" \
        "$(read_value "$md/sync_action")" "$(read_value "$md/sync_completed")"
      for member in "$md"/dev-*; do
        [ -d "$member" ] || continue
        device=${member##*/dev-}
        printf 'member\t%s\t%s\t%s\n' "$name" "$device" "$(read_value "$member/state")"
      done
    elif [ -e "$disk/device" ]; then
      printf 'disk\t%s\t%s\t%s\n' "$name" \
        "$(read_value "$disk/size")" "$(read_value "$disk/device/model")"
    fi
  done
fi

if mounts=$(awk '$2=="/" || $1 ~ /^\/dev\// || $3=="zfs" || $3=="btrfs" {print $1, $2, $3}' /proc/self/mounts); then
  while IFS=' ' read -r source mount fs; do
    [ -n "$mount" ] || continue
    path=$(printf '%b.' "$mount")
    usage=$(stat -f -c '%S %b %f %a' "${path%.}" 2>/dev/null) || usage=
    printf 'filesystem\t%s\t%s\t%s\t%s\n' "$source" "$mount" "$fs" "$usage"
  done <<EOF
$mounts
EOF
  printf 'mounts\n'
fi`

type filesystemUsage struct {
	Total     uint64 `json:"total"`
	Used      uint64 `json:"used"`
	Available uint64 `json:"available"`
}

type filesystem struct {
	Source string           `json:"source"`
	Mount  string           `json:"mount"`
	Type   string           `json:"type"`
	Usage  *filesystemUsage `json:"usage"`
}

type physicalDisk struct {
	Name  string  `json:"name"`
	Size  *uint64 `json:"size"`
	Model string  `json:"model"`
}

type raidMember struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

type raidArray struct {
	Name       string       `json:"name"`
	Level      string       `json:"level"`
	ArrayState string       `json:"arrayState"`
	Health     string       `json:"health"`
	Devices    *uint64      `json:"devices"`
	Degraded   *uint64      `json:"degraded"`
	SyncAction string       `json:"syncAction"`
	Progress   *float64     `json:"progress"`
	Members    []raidMember `json:"members"`
}

type storageSample struct {
	At          time.Time      `json:"at"`
	Filesystems []filesystem   `json:"filesystems"`
	Disks       []physicalDisk `json:"disks"`
	RAID        []raidArray    `json:"raid"`
}

type storageView struct {
	State  string         `json:"state"`
	Latest *storageSample `json:"latest"`
}

func (m *metrics) pollStorage(ctx context.Context, host *sshHost) {
	ticker := time.NewTicker(storageInterval)
	defer ticker.Stop()
	var lastError string
	for ctx.Err() == nil {
		window, cancel := context.WithTimeout(ctx, 8*time.Second)
		raw, err := host.readCommand(window, storageCommand, 256<<10)
		cancel()
		var item storageSample
		if err == nil {
			item, err = parseStorage(raw, time.Now().UTC())
		}
		m.mu.Lock()
		switch {
		case err == nil:
			m.storage = storageView{State: "online", Latest: &item}
		case m.storage.Latest == nil:
			m.storage.State = "unavailable"
		default:
			m.storage.State = "stale"
		}
		m.mu.Unlock()
		if err == nil {
			lastError = ""
		} else if err.Error() != lastError && ctx.Err() == nil {
			lastError = err.Error()
			logHostError("storage metrics", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.storageRefresh:
		}
	}
}

var mountEscapes = strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\")

func parseStorage(raw []byte, now time.Time) (storageSample, error) {
	item := storageSample{At: now}
	mounts := make(map[string]filesystem)
	arrays := make(map[string]int)
	var hasMounts bool
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		fields := strings.SplitN(scanner.Text(), "\t", 8)
		switch {
		case fields[0] == "block" && len(fields) == 1:
			item.Disks = []physicalDisk{}
			item.RAID = []raidArray{}
		case fields[0] == "mounts" && len(fields) == 1:
			hasMounts = true
		case fields[0] == "filesystem" && len(fields) == 5:
			mount := mountEscapes.Replace(fields[2])
			if strings.HasPrefix(mount, "/") {
				mounts[mount] = filesystem{
					Source: mountEscapes.Replace(fields[1]), Mount: mount,
					Type: fields[3], Usage: parseFilesystemUsage(fields[4]),
				}
			}
		case fields[0] == "disk" && len(fields) >= 4:
			disk := physicalDisk{Name: fields[1], Model: strings.TrimSpace(strings.Join(fields[3:], "\t"))}
			if sectors := parseStorageCount(fields[2]); sectors != nil && *sectors <= math.MaxUint64/512 {
				size := *sectors * 512
				disk.Size = &size
			}
			item.Disks = append(item.Disks, disk)
		case fields[0] == "raid" && len(fields) == 8:
			array := raidArray{
				Name: fields[1], Level: fields[2], ArrayState: fields[3],
				Devices: parseStorageCount(fields[4]), Degraded: parseStorageCount(fields[5]),
				SyncAction: fields[6], Members: []raidMember{},
			}
			array.Health = raidHealth(array)
			if array.SyncAction != "" && array.SyncAction != "idle" {
				array.Progress = parseSyncProgress(fields[7])
			}
			arrays[array.Name] = len(item.RAID)
			item.RAID = append(item.RAID, array)
		case fields[0] == "member" && len(fields) == 4:
			if index, exists := arrays[fields[1]]; exists {
				array := &item.RAID[index]
				array.Members = append(array.Members, raidMember{Name: fields[2], State: fields[3]})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return item, err
	}
	if !hasMounts && item.Disks == nil && item.RAID == nil {
		return item, errors.New("host did not return storage metrics")
	}
	if hasMounts {
		item.Filesystems = make([]filesystem, 0, len(mounts))
		for _, fs := range mounts {
			item.Filesystems = append(item.Filesystems, fs)
		}
		sort.Slice(item.Filesystems, func(i, j int) bool {
			return item.Filesystems[i].Mount < item.Filesystems[j].Mount
		})
	}
	return item, nil
}

func parseFilesystemUsage(value string) *filesystemUsage {
	fields := strings.Fields(value)
	if len(fields) != 4 {
		return nil
	}
	var counts [4]uint64
	for i, field := range fields {
		number, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return nil
		}
		counts[i] = number
	}
	unit, total, free, available := counts[0], counts[1], counts[2], counts[3]
	if unit == 0 || total == 0 || total > math.MaxUint64/unit || free > total || available > free {
		return nil
	}
	return &filesystemUsage{Total: total * unit, Used: (total - free) * unit, Available: available * unit}
}

func parseStorageCount(value string) *uint64 {
	count, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return nil
	}
	return &count
}

func raidHealth(array raidArray) string {
	switch array.ArrayState {
	case "clear", "inactive", "suspended":
		return "inactive"
	case "broken":
		return "failed"
	}
	if array.Degraded != nil && *array.Degraded > 0 {
		return "degraded"
	}
	switch array.ArrayState {
	case "readonly", "read-auto":
		return "read-only"
	case "write-pending":
		return "write-blocked"
	case "clean", "active", "active-idle":
		if array.Degraded != nil || array.Level == "raid0" || array.Level == "linear" {
			return "healthy"
		}
	}
	return "unknown"
}

func parseSyncProgress(value string) *float64 {
	done, total, found := strings.Cut(value, "/")
	if !found {
		return nil
	}
	completed, target := parseStorageCount(done), parseStorageCount(total)
	if completed == nil || target == nil || *target == 0 || *completed > *target {
		return nil
	}
	progress := float64(*completed) / float64(*target)
	return &progress
}
