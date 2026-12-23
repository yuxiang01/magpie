package settings

import "github.com/yetone/magpie/internal/filelock"

// Serialize writers across processes, including while a merge reads the catalog.
var settingsWriters = filelock.Mutex{Path: func() string { return Path() + ".lock" }}

func lockFile() func() {
	settingsWriters.Lock()
	unlock := lockFileIO()
	return func() {
		unlock()
		settingsWriters.Unlock()
	}
}

// Update returns the merged settings and the snapshot they came from.
// Catalog validation reads settings too, so only hold fileMu for the IO.
func Update(merge func(Settings) (Settings, error)) (in, cur Settings, err error) {
	settingsWriters.Lock()
	defer settingsWriters.Unlock()
	unlock := lockFileIO()
	cur, err = loadChecked()
	unlock()
	if err != nil {
		return in, cur, err
	}
	in, err = merge(cur)
	if err != nil {
		return in, cur, err
	}
	defer lockFileIO()()
	return in, cur, save(in, false)
}
