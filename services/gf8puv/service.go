package gf8puv

import (
	"database/sql"

	"github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/internal/services_manager"
	"github.com/StillJC/e-AmuseLink/services/core"
	core_modules "github.com/StillJC/e-AmuseLink/services/core/modules"
	"github.com/StillJC/e-AmuseLink/services/gf8puv/db"
	"github.com/StillJC/e-AmuseLink/services/gf8puv/modules"
	"github.com/StillJC/e-AmuseLink/services/gf8puv/providers"
	gfdm_constants "github.com/StillJC/e-AmuseLink/services/gfdm_common/constants"
	gfdm_common "github.com/StillJC/e-AmuseLink/services/gfdm_common/modules"
)

const SERVICE_NAME = "C08:*:B:*"
const GAME_TYPE = int(gfdm_constants.GameTypeGuitar)

type service struct {
	manager services_manager.ServicesManager

	moduleMap services_manager.ModuleMap
}

func (s *service) AcceptsRequest(model models.ModelString) bool {
	serviceModel := models.ModelString(SERVICE_NAME)
	return model.Model() == serviceModel.Model() && model.Spec() == serviceModel.Spec()
}

func (s *service) GetModuleMap() services_manager.ModuleMap {
	return s.moduleMap
}

func New(manager services_manager.ServicesManager, conn *sql.DB) services_manager.Service {
	db := db.New(conn)

	return &service{
		manager: manager,
		moduleMap: services_manager.ModuleMap{
			"services":   manager.ResolveModule(core.SERVICE_NAME, "services"),
			"posevent":   manager.ResolveModule(core.SERVICE_NAME, "posevent"),
			"pcbtracker": manager.ResolveModule(core.SERVICE_NAME, "pcbtracker"),
			"numbering":  manager.ResolveModule(core.SERVICE_NAME, "numbering"),

			"userid": gfdm_common.NewModuleUserId(
				providers.NewUserIdDataProvider(db, GAME_TYPE),
			),
			"message": gfdm_common.NewModuleMessage(
				providers.NewMessageDataProvider(db, GAME_TYPE),
			),
			"demomusic": gfdm_common.NewModuleDemoMusic(
				providers.NewDemoMusicDataProvider(db, GAME_TYPE),
			),

			"local": modules.NewModuleLocal(conn, GAME_TYPE),

			"keepalive": core_modules.NewModuleConstant("keepalive", "pa=127.0.0.1&ga=127.0.0.1&ping=ping://127.0.0.1&ntp=ntp://162.159.200.123"),
		},
	}
}
