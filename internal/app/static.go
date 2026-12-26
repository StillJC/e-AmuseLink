package app

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
	"github.com/StillJC/e-AmuseLink/internal/remote"
)

// privateFiles decides which files the game service never serves, on either listener, whatever the static
// configuration says: e-AmuseLink's own files. It works from paths and file identities only; it does not look for
// copies of private data by their contents.
type privateFiles struct {
	root  string   // the data folder, links resolved
	known []string // e-AmuseLink's own files, by path: their identities are compared too, so a hard link is caught
}

func newPrivateFiles(dataDir, dbPath string) *privateFiles {
	root, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		root = dataDir
	}
	p := &privateFiles{root: root}
	for _, f := range []string{datadir.ConfigFile, "e-AmuseLink.lock",
		filepath.Join(remote.Dir, "authority.key"), filepath.Join(remote.Dir, "server.key"),
		filepath.Join(remote.Dir, remote.ClientsFile)} {
		p.known = append(p.known, filepath.Join(dataDir, f))
	}
	if dbPath != "" {
		// The canonical database path (App.loadConfig), with SQLite's files beside it.
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			p.known = append(p.known, dbPath+suffix)
		}
	}
	return p
}

// path reports whether a file, at its resolved path, is private by where it is or what it is called: anything
// directly in the data folder (configuration, database, lock), anything in its backups, logs or remote folders, the
// database and its side files wherever configured, and anything named like a key, a credential file or a credentials
// list.
func (p *privateFiles) path(full string) bool {
	base := strings.ToLower(filepath.Base(full))
	switch filepath.Ext(base) {
	case ".pem", ".key", ".p12", ".pfx":
		return true
	}
	if strings.HasPrefix(base, remote.ClientsFile) {
		return true
	}
	for _, k := range p.known {
		if r, err := filepath.EvalSymlinks(k); err == nil && samePath(r, full) {
			return true
		}
	}
	rel, err := filepath.Rel(p.root, full)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	first, _, nested := strings.Cut(rel, string(filepath.Separator))
	if !nested {
		return true
	}
	for _, d := range []string{datadir.BackupsDir, datadir.LogsDir, remote.Dir} {
		if samePath(first, d) {
			return true
		}
	}
	return false
}

// identity reports whether an opened file is one of e-AmuseLink's own files under another name: a hard link.
func (p *privateFiles) identity(fi os.FileInfo) bool {
	for _, k := range p.known {
		if ki, err := os.Stat(k); err == nil && os.SameFile(fi, ki) {
			return true
		}
	}
	return false
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// staticFile is one update file a file list named, bound to the file that was checked at start. Each request checks
// again that the configured path still resolves to that file, through any link or junction, and that the file opened
// is not one of e-AmuseLink's own: a link changed after start, or a hard link to a private file, is refused.
type staticFile struct {
	configured string // as configured, links unresolved
	full       string // resolved at start
	private    *privateFiles
}

func (f staticFile) serve(c echo.Context) error {
	resolved, err := filepath.EvalSymlinks(f.configured)
	if err != nil || !samePath(resolved, f.full) {
		return echo.ErrNotFound
	}
	return serveChecked(c, resolved, f.private)
}

// serveChecked serves the file at resolved, a path with links resolved, unless it is private or not a regular file.
func serveChecked(c echo.Context, resolved string, private *privateFiles) error {
	if private.path(resolved) {
		return echo.ErrNotFound
	}
	file, err := os.Open(resolved)
	if err != nil {
		return echo.ErrNotFound
	}
	defer file.Close()
	fi, err := file.Stat()
	if err != nil || !fi.Mode().IsRegular() || private.identity(fi) {
		return echo.ErrNotFound
	}
	http.ServeContent(c.Response(), c.Request(), fi.Name(), fi.ModTime(), file)
	return nil
}

// folderHandler serves a folder exposed whole (static.expose_folders) to requests received on a loopback address only,
// not on the local network's, which has the same router: any regular file inside it, links resolved, that is not
// private. Folders are not listed and have no index page.
func folderHandler(root string, private *privateFiles) echo.HandlerFunc {
	return func(c echo.Context) error {
		if !onLoopback(c.Request()) {
			return echo.ErrNotFound
		}
		p, err := url.PathUnescape(c.Param("*"))
		if err != nil {
			return echo.ErrNotFound
		}
		rel := filepath.FromSlash(strings.TrimPrefix(path.Clean("/"+p), "/"))
		if rel == "" || !filepath.IsLocal(rel) {
			return echo.ErrNotFound
		}
		resolved, err := filepath.EvalSymlinks(filepath.Join(root, rel))
		if err != nil {
			return echo.ErrNotFound
		}
		if r, err := filepath.Rel(root, resolved); err != nil || !filepath.IsLocal(r) {
			return echo.ErrNotFound
		}
		return serveChecked(c, resolved, private)
	}
}

// staticRoutes are the configured update files.
type staticRoutes struct {
	files   map[string]staticFile // by URL path, as the router matches it: the same on every listener
	folders map[string]string     // URL prefix → folder, links resolved: loopback only; see folderHandler
	private *privateFiles
}

// register adds the routes: files on both routers, folders on the game service's own only.
func (s *staticRoutes) register(local, remoteRouter *echo.Echo) {
	paths := make([]string, 0, len(s.files))
	for p := range s.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		local.GET(p, s.files[p].serve)
		remoteRouter.GET(p, s.files[p].serve)
	}
	for prefix, root := range s.folders {
		local.GET(strings.TrimSuffix(prefix, "/")+"/*", folderHandler(root, s.private))
	}
}

// loadStaticRoutes reads the static configuration. Relative paths are inside the data folder. A file list names the
// files to serve; each must resolve, links included, to a regular file inside its folder that is not private. A URL
// path listed more than once is served from its last entry, on every listener. Folders exposed whole are served to
// this computer only.
func loadStaticRoutes(cfg *config.Config, dataDir, dbPath string, logger *log.Logger) (*staticRoutes, error) {
	s := &staticRoutes{files: map[string]staticFile{}, folders: map[string]string{}, private: newPrivateFiles(dataDir, dbPath)}
	inData := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dataDir, p)
	}

	for _, folder := range cfg.Static.Folders {
		dataPath := inData(folder.DataPath)

		if folder.FileList == nil {
			if cfg.Static.ExposeFolders {
				root, err := filepath.EvalSymlinks(dataPath)
				if err != nil {
					logger.Printf("static folder %s not used: %v", dataPath, err)
					continue
				}
				logger.Printf("exposing static folder to this computer only, without e-AmuseLink's own files: %v -> %v",
					folder.StaticPath, dataPath)
				s.folders[folder.StaticPath] = root
			}
			continue
		}

		listPath := inData(*folder.FileList)
		jsonBytes, err := readBounded(listPath, 16<<20)
		if err != nil {
			logger.Printf("static file list %s not used: %v", listPath, err)
			continue
		}

		var staticFileList struct {
			Files []struct {
				OverridePath *string `json:"override_path"`
				FilePath     string  `json:"path"`
			}
		}
		if err := json.Unmarshal(jsonBytes, &staticFileList); err != nil {
			return nil, fmt.Errorf("static file list %s: %w", listPath, err)
		}

		root, err := filepath.EvalSymlinks(dataPath)
		if err != nil {
			logger.Printf("static folder %s not used: %v", dataPath, err)
			continue
		}

		exposed := 0
		for _, file := range staticFileList.Files {
			if !filepath.IsLocal(file.FilePath) {
				logger.Printf("not exposing static file outside %v: %v", dataPath, file.FilePath)
				continue
			}
			configured := filepath.Join(root, file.FilePath)
			full, err := filepath.EvalSymlinks(configured)
			if err != nil {
				logger.Printf("not exposing static file %v: %v", file.FilePath, err)
				continue
			}
			if rel, err := filepath.Rel(root, full); err != nil || !filepath.IsLocal(rel) {
				logger.Printf("not exposing static file that links outside %v: %v", dataPath, file.FilePath)
				continue
			}
			if s.private.path(full) {
				logger.Printf("not exposing static file %v: it is one of e-AmuseLink's own files", file.FilePath)
				continue
			}
			if fi, err := os.Stat(full); err != nil || !fi.Mode().IsRegular() || s.private.identity(fi) {
				logger.Printf("not exposing static file %v: not a regular update file", file.FilePath)
				continue
			}

			urlPath := file.FilePath
			if file.OverridePath != nil {
				urlPath = *file.OverridePath
			}
			absPath, err := url.JoinPath(folder.StaticPath, filepath.ToSlash(urlPath))
			if err != nil {
				return nil, fmt.Errorf("static file %s: %w", urlPath, err)
			}
			if strings.ContainsAny(absPath, ":*") {
				// The router would read these as parameters and match other paths.
				logger.Printf("not exposing static file %v: its URL path holds : or *", file.FilePath)
				continue
			}
			if prev, dup := s.files[absPath]; dup && !samePath(prev.full, full) {
				logger.Printf("static path %s is listed more than once; its last entry is served", absPath)
			}
			s.files[absPath] = staticFile{configured: configured, full: full, private: s.private}
			exposed++
		}
		logger.Printf("exposing %d static files at %s", exposed, strings.TrimSuffix(folder.StaticPath, "/")+"/")
	}
	return s, nil
}
