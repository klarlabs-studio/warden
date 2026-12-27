package buildcache

import (
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.klarlabs.de/warden/internal/infrastructure/rootfile"
)

// Cache is one build cache of a repository.
type Cache struct {
	Dir string
	// Worktree is the folder of the checkout it belongs to, "" when unknown.
	Worktree string
	// Gone means that this folder no longer exists.
	Gone bool
	// Used is when it was last used, zero when nothing tells.
	Used time.Time
	// Size includes what an interrupted deletion left. Err is why it could not
	// be measured.
	Size int64
	Err  error
}

// Listed is a cache that All found.
type Listed struct {
	Dir    string
	common string
}

// Clean is the function Clean for a listed cache. The git folder it keeps to is
// the one the list was made for, whatever has become of the path since.
func (l Listed) Clean() (Eviction, error) { return cleanIn(l.common, l.Dir) }

// All lists the caches List measures, without measuring them.
func All(own string) ([]Listed, error) {
	caches, err := repositoryCaches(own)
	listed := make([]Listed, 0, len(caches))
	for _, c := range caches {
		listed = append(listed, Listed{Dir: c.dir, common: c.common})
	}
	return listed, err
}

// List measures all build caches of the repository that the cache at own
// belongs to, the most recently used first. It takes no lock: even to try one
// would make a run that starts at that moment build without its cache. An error
// means that there can be more caches than the listed ones.
func List(own string) ([]Cache, error) {
	all, err := repositoryCaches(own)
	caches := make([]Cache, len(all))
	var measured sync.WaitGroup
	slots := make(chan struct{}, 4) // walking many files waits for the disk
	for i, c := range all {
		caches[i] = Cache{Dir: c.dir, Worktree: folderOf(c.dir), Gone: c.gone, Used: c.used}
		measured.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			for _, dir := range []string{c.dir, removingPath(c.dir)} {
				size, err := Size(dir)
				if err != nil {
					caches[i].Err = err
					continue
				}
				caches[i].Size += size
			}
		})
	}
	measured.Wait()
	return caches, err
}

// gitdirLimit bounds git's file with the path of a worktree.
const gitdirLimit = 8 << 10

// folderOf is the folder of the checkout with the cache at dir, "" when git's
// files do not tell.
func folderOf(dir string) string {
	gitDir := filepath.Dir(filepath.Dir(filepath.Clean(dir)))
	if gitDir != commonDir(dir) {
		if dotGit := dotGitOf(gitDir); dotGit != "" {
			return filepath.Dir(dotGit)
		}
		return ""
	}
	if filepath.Base(gitDir) == ".git" {
		return filepath.Dir(gitDir)
	}
	return ""
}

// dotGitOf is the .git file of the linked worktree with git's entry gitDir, ""
// when that is not a plain file with a path in it.
func dotGitOf(gitDir string) string {
	content, err := rootfile.Read(filepath.Dir(gitDir), filepath.Base(gitDir), "gitdir", gitdirLimit)
	dotGit := strings.TrimSpace(string(content))
	if err != nil || dotGit == "" {
		return ""
	}
	if !filepath.IsAbs(dotGit) { // worktree.useRelativePaths
		dotGit = filepath.Join(gitDir, dotGit)
	}
	return dotGit
}
