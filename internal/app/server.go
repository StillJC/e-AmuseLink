package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/logsafe"
	"github.com/StillJC/e-AmuseLink/internal/services_manager"

	"github.com/StillJC/e-AmuseLink/services/core"

	"github.com/StillJC/e-AmuseLink/services/dm10"
	"github.com/StillJC/e-AmuseLink/services/dm7"
	"github.com/StillJC/e-AmuseLink/services/dm7puv"
	"github.com/StillJC/e-AmuseLink/services/dm8"
	"github.com/StillJC/e-AmuseLink/services/dm9"

	"github.com/StillJC/e-AmuseLink/services/gf10"
	"github.com/StillJC/e-AmuseLink/services/gf11"
	"github.com/StillJC/e-AmuseLink/services/gf8"
	"github.com/StillJC/e-AmuseLink/services/gf8puv"
	"github.com/StillJC/e-AmuseLink/services/gf9"
)

// newGameServer builds the game service's HTTP server: every eamold service registered exactly as eamold's main did,
// on the same routes, with the same timeouts.
func newGameServer(cfg *config.Config, db *sql.DB, dataDir string, observer services_manager.RequestObserver,
	logger *log.Logger, logOutput io.Writer) (*http.Server, error) {
	manager := services_manager.NewServicesManagerWithObserver(*cfg, observer)

	manager.RegisterService(core.SERVICE_NAME, core.New(manager, db))

	manager.RegisterService(gf8.SERVICE_NAME, gf8.New(manager, db))
	manager.RegisterService(gf8puv.SERVICE_NAME, gf8puv.New(manager, db))
	manager.RegisterService(gf9.SERVICE_NAME, gf9.New(manager, db))
	manager.RegisterService(gf10.SERVICE_NAME, gf10.New(manager, db, cfg.EemallShopServer.ServerAddress))
	manager.RegisterService(gf11.SERVICE_NAME, gf11.New(manager, db, cfg.EemallShopServer.ServerAddress))

	manager.RegisterService(dm7.SERVICE_NAME, dm7.New(manager, db))
	manager.RegisterService(dm7puv.SERVICE_NAME, dm7puv.New(manager, db))
	manager.RegisterService(dm8.SERVICE_NAME, dm8.New(manager, db))
	manager.RegisterService(dm9.SERVICE_NAME, dm9.New(manager, db, cfg.EemallShopServer.ServerAddress))
	manager.RegisterService(dm10.SERVICE_NAME, dm10.New(manager, db, cfg.EemallShopServer.ServerAddress))

	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.Logger.SetOutput(logOutput)

	e.Use(requestLog(logger))
	// A handler panic answers 500, as before. Its stack is logged without argument values; the panic's value is not
	// logged, since it can quote the request.
	e.Use(middleware.RecoverWithConfig(middleware.RecoverConfig{
		LogErrorFunc: func(c echo.Context, err error, stack []byte) error {
			logger.Printf("request handler panicked\n%s", logsafe.Stack(stack))
			return err
		},
	}))

	e.POST("/", manager.Handler)
	e.POST("/services", manager.Handler)

	if err := addStaticFiles(e, cfg, dataDir, logger); err != nil {
		return nil, err
	}

	return &http.Server{
		Handler: e,
		// A client that stops sending or reading cannot hold a connection open.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          logger,
	}, nil
}

// requestLog logs one line per request: method, the route it matched, status and duration. The URL is not logged,
// since its query can carry anything; the route is one of the server's own paths.
func requestLog(logger *log.Logger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			start := time.Now()
			err := next(c)
			if err != nil {
				c.Error(err) // answer now, so the status logged is the one sent
			}
			route := c.Path()
			if route == "" {
				route = "(no route)"
			}
			logger.Printf("%s %s %d %s", knownMethod(c.Request().Method), route, c.Response().Status,
				time.Since(start).Round(time.Microsecond))
			return err
		}
	}
}

func knownMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// addStaticFiles exposes configured update files (ee'mall data). Relative paths are inside the data folder. A file
// list names the files to serve; each must resolve, links included, to a file inside its folder.
func addStaticFiles(e *echo.Echo, cfg *config.Config, dataDir string, logger *log.Logger) error {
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
				logger.Printf("exposing static folder: %v -> %v", folder.StaticPath, dataPath)
				e.Static(folder.StaticPath, dataPath)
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
			return fmt.Errorf("static file list %s: %w", listPath, err)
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
			full, err := filepath.EvalSymlinks(filepath.Join(root, file.FilePath))
			if err != nil {
				logger.Printf("not exposing static file %v: %v", file.FilePath, err)
				continue
			}
			if rel, err := filepath.Rel(root, full); err != nil || !filepath.IsLocal(rel) {
				logger.Printf("not exposing static file that links outside %v: %v", dataPath, file.FilePath)
				continue
			}

			urlPath := file.FilePath
			if file.OverridePath != nil {
				urlPath = *file.OverridePath
			}
			absPath, err := url.JoinPath(folder.StaticPath, filepath.ToSlash(urlPath))
			if err != nil {
				return fmt.Errorf("static file %s: %w", urlPath, err)
			}
			e.File(absPath, full)
			exposed++
		}
		logger.Printf("exposing %d static files at %s", exposed, strings.TrimSuffix(folder.StaticPath, "/")+"/")
	}
	return nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}
