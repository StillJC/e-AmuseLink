package modules

import (
	"encoding/xml"
	"fmt"

	internal_models "github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/internal/services_manager"
	"github.com/StillJC/e-AmuseLink/services/gfdm_common/models"
	"github.com/StillJC/e-AmuseLink/utils"
)

type moduleShopinf struct {
	name    string
	manager services_manager.ServicesManager
}

func NewModuleShopinf(manager services_manager.ServicesManager) *moduleShopinf {
	return &moduleShopinf{
		name:    "shopinf",
		manager: manager,
	}
}

func (m *moduleShopinf) Name() string {
	return m.name
}

func (m *moduleShopinf) Url() *string {
	return nil
}

func (m *moduleShopinf) Dispatch(elm internal_models.MethodXmlElement) (any, error) {
	switch elm.Module {
	case "shopinf":
		{
			switch elm.Method {
			case "getsservip":
				return m.getsservip(elm)
			}
		}
	}

	return nil, fmt.Errorf("unknown call %s %s %s", elm.Model, elm.Module, elm.Method)
}

func (m *moduleShopinf) getsservip(elm internal_models.MethodXmlElement) (any, error) {
	var request models.Request_Shopinf_GetSServIp

	if err := utils.UnserializeEtreeElement(elm.Element, &request); err != nil {
		panic(err)
	}

	return &models.Response_Shopinf_GetSServIp{
		XMLName: xml.Name{Local: elm.Module},
		Method:  elm.Method,

		ShopServerIp: models.Response_Shopinf_GetSServIp_ShopServerIp{
			IpAddress: m.manager.ShopServer(elm.Ctx),
		},
	}, nil
}
