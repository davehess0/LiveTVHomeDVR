package main

import (
	"os"
	"path/filepath"
	"strings"
)

// Movies and TV shows go in separate folders inside the recordings folder, so Plex and Jellyfin
// can have a Movies library and a TV Shows library:
//
//	Movies/No Country for Old Men/No Country for Old Men (2026-12-04 1900).ts
//	TV Shows/South Park/South Park - S04E15 - Fat Camp (2026-12-01 2000).ts
const (
	moviesFolder = "Movies"
	showsFolder  = "TV Shows"
)

// kindFolder is the top folder a recording belongs in.
func kindFolder(r Recording) string {
	if isMovie(Airing{Categories: r.Categories, SeriesID: r.SeriesID}) {
		return moviesFolder
	}
	return showsFolder
}

// inKindFolder: the file is already under Movies/ or TV Shows/.
func inKindFolder(file string) bool {
	top := strings.SplitN(filepath.ToSlash(file), "/", 2)[0]
	return top == moviesFolder || top == showsFolder
}

// sortIntoKindFolders moves recordings made before there were Movies and TV Shows folders into
// them, with the show's poster. Run at start, before anything records or reads the files.
func (a *App) sortIntoKindFolders() {
	moved, failed := 0, 0
	for _, r := range a.recs.all() {
		if r.File == "" || inKindFolder(r.File) {
			continue
		}
		newFile := filepath.Join(kindFolder(r), r.File)
		from, to := filepath.Join(a.recDir, r.File), filepath.Join(a.recDir, newFile)
		if _, err := os.Stat(from); err != nil {
			// No file (still to record, or gone): just record where it goes from now on.
			if os.IsNotExist(err) && r.Status != "done" {
				a.recs.update(r.ID, func(x *Recording) { x.File = newFile })
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			failed++
			continue
		}
		if _, err := os.Stat(to); err == nil {
			failed++ // never overwrite
			continue
		}
		if err := os.Rename(from, to); err != nil {
			failed++
			continue
		}
		a.recs.update(r.ID, func(x *Recording) { x.File = newFile })
		moved++
		// The poster goes with the show; the old folder goes once nothing else is in it.
		oldDir, newDir := filepath.Dir(from), filepath.Dir(to)
		if _, err := os.Stat(filepath.Join(newDir, posterFile)); os.IsNotExist(err) {
			_ = os.Rename(filepath.Join(oldDir, posterFile), filepath.Join(newDir, posterFile))
		}
		if left, _ := os.ReadDir(oldDir); len(left) == 1 && left[0].Name() == posterFile {
			_ = os.Remove(filepath.Join(oldDir, posterFile))
		}
		_ = os.Remove(oldDir) // only when empty
	}
	a.recs.save()
	if moved > 0 {
		ev("DONE", "moved %d recordings into the Movies and TV Shows folders", moved)
	}
	if failed > 0 {
		ev("WARN", "couldn't move %d recordings into the Movies and TV Shows folders · they stay where they are", failed)
	}
}
