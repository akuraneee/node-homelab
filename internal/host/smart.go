package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

var blockPath = regexp.MustCompile("^/dev/[a-zA-Z0-9_-]+$")

func WriteSMART(ctx context.Context, output string, devices []string) error {
	if !filepath.IsAbs(output) || len(devices) == 0 || len(devices) > 64 {
		return errors.New("provide an absolute output path and 1–64 explicit block devices")
	}
	snapshot := struct {
		Time  int64                 `json:"time"`
		Disks map[string]smartEntry `json:"disks"`
	}{time.Now().Unix(), map[string]smartEntry{}}
	for _, device := range devices {
		if !blockPath.MatchString(device) {
			return errors.New("invalid device name, expected a direct /dev block device")
		}
		info, err := os.Lstat(device)
		if err != nil || info.Mode()&os.ModeDevice == 0 || info.Mode()&os.ModeCharDevice != 0 {
			continue
		}
		ctx, stop := context.WithTimeout(ctx, 12*time.Second)
		raw, _ := exec.CommandContext(ctx, "/usr/sbin/smartctl", "-j", "-H", "-A", device).Output()
		stop()
		var value struct {
			Temperature struct{ Current *float64 }
			SmartStatus *struct{ Passed bool } `json:"smart_status"`
		}
		if len(raw) > 1<<20 || json.Unmarshal(raw, &value) != nil {
			continue
		}
		item := smartEntry{Temperature: value.Temperature.Current}
		if item.Temperature != nil && (*item.Temperature < -40 || *item.Temperature > 150) {
			item.Temperature = nil
		}
		if value.SmartStatus != nil {
			if value.SmartStatus.Passed {
				item.Health = "passed"
			} else {
				item.Health = "failed"
			}
		}
		if item.Temperature != nil || item.Health != "" {
			snapshot.Disks[filepath.Base(device)] = item
		}
	}
	f, err := os.CreateTemp(filepath.Dir(output), ".smart-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(snapshot); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0640); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), output); err != nil {
		return err
	}
	if len(snapshot.Disks) == 0 {
		return errors.New("no configured disk returned readable SMART data")
	}
	return nil
}
