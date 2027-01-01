package feed

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// Current returns the newest release of each item that can be loaded.
func (f *Feed) Current() (list []Entry) {
	shown, newest := map[string]bool{}, map[string]string{}
	for _, e := range f.Entries { // the newest of an item is first
		if e.Format == "" || shown[e.Version] || newest[e.Item] > e.Date {
			continue
		}
		shown[e.Version], newest[e.Item] = true, e.Date
		list = append(list, e)
	}
	return list
}

// Missing says that a release builds on one that the list doesn't have.
type Missing struct{ Version string }

func (m Missing) Error() string {
	return fmt.Sprintf("this release builds on %s, which can't be loaded from this list", m.Version)
}

// Needed returns a release and all that it builds on. others says that files are there for what is missing;
// loading checks whether they fit.
func (f *Feed) Needed(e Entry, others bool) ([]Entry, error) {
	all, seen := []Entry{e}, map[string]bool{e.Version: true}
	for i := 0; i < len(all); i++ {
		for _, version := range all[i].Needs {
			if seen[version] {
				continue
			}
			seen[version] = true
			n, err := f.Find(version)
			if err != nil {
				if others {
					continue
				}
				return nil, Missing{version}
			}
			all = append(all, n)
		}
	}
	return all, nil
}

// DownloadAll downloads releases into folders of their own, and returns the names of the files.
func (f *Feed) DownloadAll(ctx context.Context, list []Entry, folder string, progress func(e Entry, done, total int64)) (names []string, err error) {
	for i, e := range list {
		own := filepath.Join(folder, strconv.Itoa(i))
		if err := os.Mkdir(own, 0o700); err != nil {
			return nil, err
		}
		name, err := f.Download(ctx, e, own, func(done, total int64) { progress(e, done, total) })
		if err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, nil
}
