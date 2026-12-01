package main

import (
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Keeping the disk from filling up:
//   - a series can keep only its newest N episodes (Rule.KeepLast);
//   - when free space drops below Settings.MinFreeGB, the oldest recordings you've watched are
//     deleted until there's room again. Unwatched recordings are never deleted for space.

// watched: marked watched, or played to within the last tenth.
func (r *Recording) watchedEnough() bool {
	length := r.until() - r.from()
	return r.Watched || (length > 0 && r.Position >= length*9/10)
}

// deleteRecording removes a recording from the list and deletes its file (and the show's folder,
// if that was its last file).
func (a *App) deleteRecording(id string) error {
	rec, ok := a.recs.get(id)
	if !ok {
		return nil
	}
	if rec.File != "" {
		path := filepath.Join(a.recDir, rec.File)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		// The show's folder goes when its last recording does (its poster with it).
		dir := filepath.Dir(path)
		if left, _ := os.ReadDir(dir); len(left) == 1 && left[0].Name() == posterFile {
			_ = os.Remove(filepath.Join(dir, posterFile))
		}
		_ = os.Remove(dir) // only succeeds when the folder is empty
	}
	a.recs.mu.Lock()
	delete(a.recs.items, id)
	a.recs.mu.Unlock()
	return nil
}

var lowSpaceWarned time.Time

// cleanup applies the series' "keep the newest N" and the free-space guard. Cheap; runs every minute
// and after each recording.
func (a *App) cleanup() {
	changed := false

	// Series that keep only their newest episodes.
	for _, rule := range a.rules.list() {
		if rule.KeepLast <= 0 {
			continue
		}
		var done []Recording
		for _, r := range a.recs.all() {
			if r.RuleID == rule.ID && r.Status == "done" {
				done = append(done, r)
			}
		}
		sort.Slice(done, func(i, j int) bool { return done[i].Start > done[j].Start })
		for _, r := range done[min(len(done), rule.KeepLast):] {
			if err := a.deleteRecording(r.ID); err != nil {
				ev("WARN", "couldn't delete %s %s: %v", r.Title, r.Episode, err)
				continue
			}
			ev("DONE", "deleted %s %s · the series keeps its newest %d", r.Title, r.Episode, rule.KeepLast)
			changed = true
		}
	}

	// Free space.
	a.mu.RLock()
	minFree := int64(a.settings.MinFreeGB) << 30
	a.mu.RUnlock()
	if minFree > 0 {
		free, _ := diskSpace(a.recDir)
		if free >= 0 && free < minFree {
			var watched []Recording
			for _, r := range a.recs.all() {
				if r.Status == "done" && r.watchedEnough() {
					watched = append(watched, r)
				}
			}
			sort.Slice(watched, func(i, j int) bool { return watched[i].Start < watched[j].Start })
			for _, r := range watched {
				if free >= minFree {
					break
				}
				if err := a.deleteRecording(r.ID); err != nil {
					continue
				}
				ev("DONE", "deleted %s %s (watched) to keep %d GB free", r.Title, r.Episode, minFree>>30)
				changed = true
				free, _ = diskSpace(a.recDir)
			}
			if free < minFree && time.Since(lowSpaceWarned) > time.Hour {
				lowSpaceWarned = time.Now()
				ev("WARN", "only %.1f GB free and no watched recordings left to delete: delete some, or set a lower limit", float64(free)/(1<<30))
			}
		}
	}
	if changed {
		a.recs.save()
	}
}
