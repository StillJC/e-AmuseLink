package app

import (
	"database/sql"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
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
// on the same routes, with the same timeouts. It also returns the handler for the remote listener: the same services
// and the same update files, bound to the same checked files, but no folders exposed whole. dbPath is the canonical
// database path (App.loadConfig), whose files are never served.
func newGameServer(cfg *config.Config, db *sql.DB, dataDir, dbPath string, observer services_manager.RequestObserver,
	logger *log.Logger, logOutput io.Writer) (srv *http.Server, remoteHandler http.Handler, err error) {
	manager := services_manager.NewServicesManagerWithObserver(*cfg, observer)

	manager.RegisterService(core.SERVICE_NAME, core.New(manager, db))

	manager.RegisterService(gf8.SERVICE_NAME, gf8.New(manager, db))
	manager.RegisterService(gf8puv.SERVICE_NAME, gf8puv.New(manager, db))
	manager.RegisterService(gf9.SERVICE_NAME, gf9.New(manager, db))
	manager.RegisterService(gf10.SERVICE_NAME, gf10.New(manager, db))
	manager.RegisterService(gf11.SERVICE_NAME, gf11.New(manager, db))

	manager.RegisterService(dm7.SERVICE_NAME, dm7.New(manager, db))
	manager.RegisterService(dm7puv.SERVICE_NAME, dm7puv.New(manager, db))
	manager.RegisterService(dm8.SERVICE_NAME, dm8.New(manager, db))
	manager.RegisterService(dm9.SERVICE_NAME, dm9.New(manager, db))
	manager.RegisterService(dm10.SERVICE_NAME, dm10.New(manager, db))

	routes, err := loadStaticRoutes(cfg, dataDir, dbPath, logger)
	if err != nil {
		return nil, nil, err
	}
	newRouter := func() *echo.Echo {
		e := echo.New()
		e.HideBanner = true
		e.HidePort = true
		e.Logger.SetOutput(logOutput)

		e.Use(requestLog(logger))
		// A handler panic answers 500, as before. Its stack is logged without argument values; the panic's value is
		// not logged, since it can quote the request.
		e.Use(middleware.RecoverWithConfig(middleware.RecoverConfig{
			LogErrorFunc: func(c echo.Context, err error, stack []byte) error {
				logger.Printf("request handler panicked\n%s", logsafe.Stack(stack))
				return err
			},
		}))

		e.POST("/", manager.Handler)
		e.POST("/services", manager.Handler)
		return e
	}
	e, re := newRouter(), newRouter()
	e.Use(echo.WrapMiddleware(markLAN))
	routes.register(e, re)

	return &http.Server{
		Handler: e,
		// A client that stops sending or reading cannot hold a connection open.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          logger,
	}, re, nil
}

// onLoopback reports whether a request's connection was accepted on a loopback address of this computer. Nothing the
// request says is asked, and a connection whose address is not known is not on one.
func onLoopback(r *http.Request) bool {
	on, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	local, err := netip.ParseAddrPort(on.String())
	return err == nil && local.Addr().Unmap().IsLoopback()
}

// markLAN marks the requests received on the local network's address. It goes by the address the connection was
// accepted on, not by who connected: a program on this computer that uses the LAN address is on the LAN too, and is
// told addresses that work there.
func markLAN(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !onLoopback(r) {
			from := "unknown address"
			if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
				from = peer.Addr().Unmap().String()
			}
			r = r.WithContext(services_manager.WithLAN(r.Context(), from))
		}
		next.ServeHTTP(w, r)
	})
}

// requestLog logs one line per request: method, the route it matched, status and duration, and for a request from a
// remote client its credential's ID, which the server made. The URL is not logged, since its query can carry
// anything; the route is one of the server's own paths.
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
			via := ""
			if id := services_manager.Client(c.Request().Context()); id != "" {
				via = " remote client " + id
			}
			logger.Printf("%s %s %d %s%s", knownMethod(c.Request().Method), route, c.Response().Status,
				time.Since(start).Round(time.Microsecond), via)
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
