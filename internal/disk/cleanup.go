package disk

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AshokShau/gotdbot/logger"
)

const (
	maxIdle             = 2 * time.Hour
	defaultTempM4AIdle  = 30 * time.Minute
	defaultMaxCacheSize = int64(2 << 30) // 2 GiB bounded download cap
)

// SweepOptions tunes age-based and byte-cap cleanup for the downloads directory.
type SweepOptions struct {
	MaxAge        time.Duration
	TempM4AMaxAge time.Duration
	MaxTotalBytes int64
}

var log = logger.New()
var mu sync.Mutex
var downloads int
var pending = make(map[string]int)
var playing = make(map[int64]string)
var activeFilesProvider func() []string

// RegisterActiveFilesProvider registers a callback returning file paths referenced by active queues.
func RegisterActiveFilesProvider(fn func() []string) {
	mu.Lock()
	activeFilesProvider = fn
	mu.Unlock()
}

func Downloading() func() {
	mu.Lock()
	downloads++
	mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			downloads--
			mu.Unlock()
		})
	}
}

func Hold(path string) func() {
	path = localPath(path)
	if path == "" {
		return func() {}
	}
	mu.Lock()
	pending[path]++
	mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			pending[path]--
			if pending[path] == 0 {
				delete(pending, path)
			}
			mu.Unlock()
		})
	}
}

func SetPlaying(chatID int64, path string) {
	path = localPath(path)
	mu.Lock()
	previous := playing[chatID]
	if path == "" {
		delete(playing, chatID)
	} else {
		playing[chatID] = path
	}
	if previous != "" && previous != path {
		now := time.Now()
		if err := os.Chtimes(previous, now, now); err != nil && !os.IsNotExist(err) {
			log.Warn("disk cleanup: failed refreshing previous track mtime", "path", previous, "error", err)
		}
	}
	mu.Unlock()
}

func Fresh(path string) {
	path = localPath(path)
	if path == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil && !os.IsNotExist(err) {
		log.Warn("disk cleanup: failed refreshing file mtime", "path", path, "error", err)
	}
}

func localPath(path string) string {
	if path == "" || strings.Contains(path, "://") {
		return ""
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		return resolved
	}
	return absolute
}

func Start(ctx context.Context, directory string) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Warn("disk cleanup: recovered panic in cleanup loop", "panic", r)
			}
		}()
		sweep(directory)
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sweep(directory)
			}
		}
	}()
}

func sweep(directory string) {
	SweepWithOptions(directory, SweepOptions{
		MaxAge:        maxIdle,
		TempM4AMaxAge: defaultTempM4AIdle,
		MaxTotalBytes: defaultMaxCacheSize,
	})
}

// SweepWithOptions removes expired files (with shorter TTL for temp .m4a files) and enforces
// MaxTotalBytes while protecting files referenced by pending holds, active playback, or queues.
func SweepWithOptions(directory string, opts SweepOptions) {
	if opts.MaxAge <= 0 {
		opts.MaxAge = maxIdle
	}
	if opts.TempM4AMaxAge <= 0 {
		opts.TempM4AMaxAge = defaultTempM4AIdle
	}

	root, err := filepath.Abs(directory)
	if err != nil {
		log.Warn("disk cleanup: invalid download directory", "error", err)
		return
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		log.Warn("disk cleanup: cannot resolve download directory", "error", err)
		return
	}
	workingDir, err := os.Getwd()
	if err != nil {
		log.Warn("disk cleanup: cannot resolve working directory", "error", err)
		return
	}
	if relative, err := filepath.Rel(root, workingDir); err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		log.Warn("disk cleanup: download directory contains the application directory", "directory", root)
		return
	}

	mu.Lock()
	provider := activeFilesProvider
	if downloads != 0 {
		mu.Unlock()
		return
	}
	protected := make(map[string]bool, len(pending)+len(playing))
	for path := range pending {
		if norm := localPath(path); norm != "" {
			protected[norm] = true
		}
	}
	for _, path := range playing {
		if norm := localPath(path); norm != "" {
			protected[norm] = true
		}
	}
	mu.Unlock()

	if provider != nil {
		for _, path := range provider() {
			if norm := localPath(path); norm != "" {
				protected[norm] = true
			}
		}
	}

	now := time.Now()
	generalCutoff := now.Add(-opts.MaxAge)
	tempM4ACutoff := now.Add(-opts.TempM4AMaxAge)

	type candidateFile struct {
		path    string
		modTime time.Time
		size    int64
	}

	var remaining []candidateFile
	var totalBytes int64
	var removed int
	var bytesFreed int64

	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			log.Warn("disk cleanup: cannot inspect path", "path", path, "error", walkErr)
			return nil
		}
		if entry.IsDir() {
			if strings.EqualFold(entry.Name(), "temp") {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || isTDLibInPlaceFile(entry.Name()) {
			return nil
		}
		norm := localPath(path)
		if isProtectedSnapshot(path, norm, protected) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}

		ext := strings.ToLower(filepath.Ext(path))
		cutoff := generalCutoff
		if ext == ".m4a" || ext == ".part" || ext == ".tmp" {
			cutoff = tempM4ACutoff
		}
		if !info.ModTime().After(cutoff) {
			deleted, err := removeIfUnprotected(path, norm, protected, cutoff)
			if err != nil {
				log.Warn("disk cleanup: cannot remove file", "path", path, "error", err)
			} else if deleted {
				removed++
				bytesFreed += info.Size()
			}
			return nil
		}

		totalBytes += info.Size()
		remaining = append(remaining, candidateFile{
			path:    path,
			modTime: info.ModTime(),
			size:    info.Size(),
		})
		return nil
	})
	if err != nil {
		log.Warn("disk cleanup: scan failed", "directory", root, "error", err)
	}

	if opts.MaxTotalBytes > 0 && totalBytes > opts.MaxTotalBytes {
		slices.SortFunc(remaining, func(a, b candidateFile) int {
			return a.modTime.Compare(b.modTime)
		})
		for _, cand := range remaining {
			if totalBytes <= opts.MaxTotalBytes {
				break
			}
			deleted, err := removeIfUnprotected(cand.path, localPath(cand.path), protected, cand.modTime)
			if err != nil {
				log.Warn("disk cleanup: cannot evict bounded file", "path", cand.path, "error", err)
				continue
			}
			if !deleted {
				continue
			}
			totalBytes -= cand.size
			removed++
			bytesFreed += cand.size
		}
	}

	if removed > 0 {
		log.Info("disk cleanup completed", "files", removed, "bytes", bytesFreed)
	}
}

func isProtectedSnapshot(path, norm string, protected map[string]bool) bool {
	return protected[path] || (norm != "" && protected[norm])
}

// removeIfUnprotected makes the final state check and unlink atomic with Hold,
// SetPlaying, Downloading, and Fresh registrations, all of which use mu.
func removeIfUnprotected(path, norm string, protected map[string]bool, cutoff time.Time) (bool, error) {
	if isProtectedSnapshot(path, norm, protected) {
		return false, nil
	}
	mu.Lock()
	defer mu.Unlock()
	if downloads != 0 || pending[path] > 0 || (norm != "" && pending[norm] > 0) {
		return false, nil
	}
	for _, playingPath := range playing {
		if playingPath == path || (norm != "" && playingPath == norm) {
			return false, nil
		}
	}
	if !cutoff.IsZero() {
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return false, nil
			}
			return false, err
		}
		if info.ModTime().After(cutoff) {
			return false, nil
		}
	}
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// isTDLibInPlaceFile reports whether name matches TDLib's extensionless in-place
// download naming (e.g. file_15), which TDLib manages directly in its files_directory.
func isTDLibInPlaceFile(name string) bool {
	if !strings.HasPrefix(name, "file_") || len(name) <= len("file_") {
		return false
	}
	for i := len("file_"); i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}
