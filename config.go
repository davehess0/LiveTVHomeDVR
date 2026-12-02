package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Source is one place channels come from.
type Source struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`             // "hdhomerun" or "m3u"
	Name   string   `json:"name"`             // shown in lists and logs
	URL    string   `json:"url"`              // HDHomeRun: its address; M3U: the playlist
	Guide  string   `json:"guide,omitempty"`  // M3U: XMLTV address (blank = the playlist's url-tvg)
	Tuners int      `json:"tuners,omitempty"` // M3U: streams allowed at once (0 = no limit)
	Hidden []string `json:"hidden,omitempty"` // M3U: playlist groups left out
	Device string   `json:"device,omitempty"` // HDHomeRun: its DeviceID (found automatically)
}

// Settings are the things a person changes; saved in <config>/settings.json.
type Settings struct {
	Sources []Source `json:"sources"`
	// Recordings start this early and end this late, so a show that starts or runs late isn't cut off.
	PadBeforeSec int `json:"padBeforeSec"`
	PadAfterSec  int `json:"padAfterSec"`
	// Games often run over: sports events record this much longer on top of PadAfterSec.
	SportsPadAfterSec int `json:"sportsPadAfterSec"`
	// Look for HDHomeRun tuners on the network and add them as sources.
	AutoHDHomeRun bool `json:"autoHdhomerun"`
	// Keep at least this much space free (GB) by deleting the oldest watched recordings (0 = off).
	MinFreeGB int `json:"minFreeGB"`
	// After recording: find commercial breaks; convert to H.264 ("off", "gpu" = Intel graphics,
	// "cpu" = the processor).
	DetectCommercials bool   `json:"detectCommercials"`
	Convert           string `json:"convert"`
	// Cut the commercials out of the file, where the stream itself marks them exactly (Pluto and
	// services like it, see clips.go). Breaks found any other way are only marked for skipping.
	CutCommercials bool `json:"cutCommercials"`
}

func defaultSettings() Settings {
	return Settings{PadBeforeSec: 60, PadAfterSec: 180, SportsPadAfterSec: 3600, AutoHDHomeRun: true, MinFreeGB: 20, DetectCommercials: true, Convert: "off"}
}

// saveJSON writes a file in one step (write a temporary file, then rename), so a power cut never
// leaves half a file behind.
func saveJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// loadJSON reads a file into v; a missing file leaves v as it is.
func loadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (a *App) settingsPath() string { return filepath.Join(a.cfgDir, "settings.json") }

func (a *App) saveSettings() error {
	a.mu.RLock()
	s := a.settings
	a.mu.RUnlock()
	return saveJSON(a.settingsPath(), s)
}
