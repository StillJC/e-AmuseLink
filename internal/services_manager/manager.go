package services_manager

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/beevik/etree"
	"github.com/labstack/echo/v4"
	"github.com/labstack/gommon/log"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/logsafe"
	"github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/utils/arc4"
	"github.com/StillJC/e-AmuseLink/utils/lzss"
)

// The largest request body read, and the largest a compressed body may unpack to.
const (
	maxRequestBytes      = 1 << 20
	maxDecompressedBytes = 1 << 20
)

// All modules must implement this
type Module interface {
	Name() string
	Dispatch(elm models.MethodXmlElement) (any, error)
	Url() *string
}

type ModuleMap map[string]Module

type ServicesManager interface {
	Handler(c echo.Context) error

	ResolveModule(serviceName string, moduleName string) Module
	RegisterService(name string, service Service)

	// Special functions for services module
	GetRegisteredServiceModules(model models.ModelString) map[string]Module
	Url(ctx context.Context, name string, module Module) string
	// ShopServer returns the ee'mall shop server's address for the game that sent the request with context ctx.
	ShopServer(ctx context.Context) string
}

type Service interface {
	AcceptsRequest(model models.ModelString) bool
	GetModuleMap() ModuleMap
}

// Actual services manager code
type servicesManager struct {
	serviceMap          map[string]Service
	moduleMapsByService map[string]ModuleMap
	// Requests are handled concurrently: the cache of which service accepts a model is guarded.
	serviceMapKeyLookupLock sync.RWMutex
	serviceMapKeyLookup     map[string]string
	advertised, onLAN       config.Advertised // what games are told, and those on the LAN
	observer                RequestObserver
}

// RequestObserver learns of every request that reached the services: one with a valid model and source ID, which the
// cabinet reports about itself and nothing authenticates. ok is false when a call in it failed.
type RequestObserver interface {
	RequestHandled(model models.ModelString, srcid string, from Origin, call string, ok bool)
}

// Origin is how a request reached this server, as its connection shows: the zero value for this computer.
type Origin struct {
	Client string // the remote client credential it came with
	LAN    string // the IP address it came from, when it was received on the local network's address
}

type (
	clientKey struct{}
	lanKey    struct{}
)

// WithClient marks a request's context as received from the remote client with credential id. Only the remote
// listener sets it, from the TLS connection.
func WithClient(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, clientKey{}, id)
}

// WithLAN marks a request's context as received over the local network from address. Only the game service sets it,
// from the connection.
func WithLAN(ctx context.Context, address string) context.Context {
	return context.WithValue(ctx, lanKey{}, address)
}

func lan(ctx context.Context) string {
	address, _ := ctx.Value(lanKey{}).(string)
	return address
}

// Client returns the remote client credential a request came with, or "" for any other request.
func Client(ctx context.Context) string {
	id, _ := ctx.Value(clientKey{}).(string)
	return id
}

func (m *servicesManager) ResolveModule(serviceName string, moduleName string) Module {
	if v, ok := m.moduleMapsByService[serviceName]; ok {
		if v2, ok2 := v[moduleName]; ok2 {
			return v2
		}
	}

	return nil
}

func (m *servicesManager) RegisterService(name string, service Service) {
	m.moduleMapsByService[name] = service.GetModuleMap()
	m.serviceMap[name] = service
}

func (m *servicesManager) GetRegisteredServiceModules(model models.ModelString) map[string]Module {
	if modules, ok := m.getAcceptingService(model); ok {
		return modules
	}

	return nil
}

func (m *servicesManager) UrlPath(name string, module Module) string {
	urlOverride := module.Url()

	if urlOverride != nil {
		return *urlOverride
	}

	return strings.Replace("/"+strings.Join([]string{name, module.Name()}, "/"), "//", "/", -1)
}

// told returns what the game that sent the request with context ctx is told of addresses.
func (m *servicesManager) told(ctx context.Context) config.Advertised {
	if lan(ctx) != "" {
		return m.onLAN
	}
	return m.advertised
}

func (m *servicesManager) ShopServer(ctx context.Context) string { return m.told(ctx).ShopServer }

func (m *servicesManager) Url(ctx context.Context, name string, module Module) string {
	told := m.told(ctx)
	// The configured keepalive replaces every service's own.
	if module.Name() == "keepalive" && told.Keepalive != "" {
		return told.Keepalive
	}

	urlOverride := module.Url()

	if urlOverride != nil {
		return *urlOverride
	}

	return "http://" + told.Services + "/"
}

type MethodLookup map[string]func(models.RequestCall) (any, error)

func (m *servicesManager) getAcceptingService(model models.ModelString) (ModuleMap, bool) {
	m.serviceMapKeyLookupLock.RLock()
	k, ok := m.serviceMapKeyLookup[string(model)]
	m.serviceMapKeyLookupLock.RUnlock()
	if ok {
		return m.moduleMapsByService[k], ok
	}

	for serviceKey, service := range m.serviceMap {
		if service.AcceptsRequest(model) {
			// Cache service that accepts given model
			m.serviceMapKeyLookupLock.Lock()
			m.serviceMapKeyLookup[string(model)] = serviceKey
			m.serviceMapKeyLookupLock.Unlock()
			return m.moduleMapsByService[serviceKey], true
		}
	}

	return nil, false
}

func (m *servicesManager) Dispatch(elm models.MethodXmlElement) (any, error) {
	r, _, err := m.dispatch(elm)
	return r, err
}

// dispatch also returns the name the module that took the call is registered under, or "" when none did.
func (m *servicesManager) dispatch(elm models.MethodXmlElement) (any, string, error) {
	if modules, ok := m.getAcceptingService(elm.Model); ok {
		if callback, ok2 := modules[elm.Module]; ok2 {
			r, err := callback.Dispatch(elm)
			return r, elm.Module, err
		}

		// Try all dispatch functions for the case where the module name provided in the XML doesn't match the service name
		for name, callback := range modules {
			if callback == nil {
				continue
			}

			// Modules answer "unknown call" for methods they do not have. The first module that has the method decides:
			// its answer, or its failure, which must be reported as that module's and not as an unknown call.
			r, err := callback.Dispatch(elm)
			if err == nil || !strings.HasPrefix(err.Error(), "unknown call") {
				return r, name, err
			}
		}
	}

	return nil, "", fmt.Errorf("unknown call %s %s %s", elm.Model, elm.Module, elm.Method)
}

// The key in an X-Eamuse-Info header of the form "1-xxxxxxxx-xxxx", or false when the header is not in that form.
func eamuseInfoKey(value string) (string, bool) {
	if len(value) != 15 || value[1] != '-' || value[10] != '-' {
		return "", false
	}

	key := value[2:10] + value[11:15]
	if _, err := hex.DecodeString(key); err != nil {
		return "", false
	}

	return key, true
}

// callLabel names a call for the log by names from the server's own code, never by what the request said alone: the
// module by the name it is registered under for the request's model (games send most calls under a tag no module is
// registered under, such as gamedata, which the "local" module takes), and the method only if a module recognized
// it, which it did unless the call failed as an unknown call. A name made of player data in either place is
// therefore never logged, whatever its form.
func callLabel(module string, elm models.MethodXmlElement, err error) string {
	method := ""
	if err == nil || !strings.HasPrefix(err.Error(), "unknown call") {
		method = elm.Method
	}
	return logsafe.Call(module, method)
}

// reject answers a request that does not reach the services. reason is fixed text, never from the request.
func reject(c echo.Context, status int, reason string) error {
	log.Warnf("rejected request: %s", reason)
	return c.NoContent(status)
}

func (m *servicesManager) Handler(c echo.Context) error {
	req := c.Request()
	body, err := io.ReadAll(http.MaxBytesReader(c.Response(), req.Body, maxRequestBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return reject(c, http.StatusRequestEntityTooLarge, "body too large")
		}
		return reject(c, http.StatusBadRequest, "body unreadable")
	}

	// Decrypt body if needed
	key := ""
	if v, ok := req.Header["X-Eamuse-Info"]; ok {
		// The first byte of the value seems to correspond with encryption method?
		// But I've only ever seen 1 here
		var valid bool
		if len(v) == 1 {
			key, valid = eamuseInfoKey(v[0])
		}
		if !valid {
			return reject(c, http.StatusBadRequest, "malformed X-Eamuse-Info")
		}
		if err := arc4.XORKeyStream(key, body); err != nil {
			return reject(c, http.StatusBadRequest, "X-Eamuse-Info key unusable")
		}
	}

	// Decompress body if needed
	if v, ok := req.Header["X-Compress"]; ok {
		if len(v) == 1 && v[0] == "lz77" {
			decompressed, err := lzss.Decompress(body, maxDecompressedBytes)
			if err != nil {
				return reject(c, http.StatusBadRequest, "compressed body unusable")
			}

			body = decompressed
		} else if len(v) != 1 || v[0] != "none" {
			return reject(c, http.StatusBadRequest, "unknown compression")
		}
	}

	messageEncodings := []encoding.Encoding{
		japanese.EUCJP,
		japanese.ShiftJIS,
		unicode.UTF8,
	}

	var validEncoding encoding.Encoding
	for _, messageEncoding := range messageEncodings {
		bodyString, _, err := transform.String(messageEncoding.NewDecoder(), string(body))
		if err == nil {
			_, _, err := transform.String(messageEncoding.NewEncoder(), bodyString)
			if err == nil {
				validEncoding = messageEncoding
				break
			}
		}
	}

	if validEncoding == nil {
		return reject(c, http.StatusBadRequest, "no valid encoding")
	}

	bodyString, _, err := transform.String(validEncoding.NewDecoder(), string(body))
	if err != nil {
		return reject(c, http.StatusBadRequest, "body does not decode")
	}

	doc := etree.NewDocument()
	if err := doc.ReadFromString(bodyString); err != nil {
		return reject(c, http.StatusBadRequest, "body is not XML")
	}

	call := doc.SelectElement("call")
	if call == nil {
		return reject(c, http.StatusBadRequest, "no call element")
	}

	srcid := call.SelectAttrValue("srcid", "")
	model := call.SelectAttrValue("model", "")
	modelmodels := models.ModelString(model)
	if srcid == "" {
		return reject(c, http.StatusBadRequest, "no srcid")
	}
	if !modelmodels.Valid() {
		return reject(c, http.StatusBadRequest, "malformed model")
	}

	// Request and response payloads are never written anywhere: they carry card numbers, PINs and player data. What
	// is logged about a request is its model in the form of one, the names of its calls when the server's own code
	// knows them (see callLabel), and a failure by its kind only; see logsafe.
	modelLabel := logsafe.Model(model)
	firstCall := ""
	ok := false
	if m.observer != nil {
		from := Origin{Client: Client(req.Context()), LAN: lan(req.Context())}
		defer func() { m.observer.RequestHandled(modelmodels, srcid, from, firstCall, ok) }()
	}

	responses := []any{}
	for i, methodCall := range call.ChildElements() {
		elm := models.MethodXmlElement{
			Model:    modelmodels,
			SourceId: srcid,
			Module:   methodCall.Tag,
			Method:   methodCall.SelectAttrValue("method", ""),
			Element:  methodCall,
			Ctx:      c.Request().Context(),
		}

		resp, module, err := m.dispatch(elm)
		label := callLabel(module, elm, err)
		if i == 0 {
			firstCall = label
		}

		if err != nil {
			log.Errorf("%s from %s failed: %s", label, modelLabel, logsafe.Error(err))

			// TODO: What's the proper way to respond with an error?
			return c.XML(http.StatusInternalServerError, models.Response{
				Fault:  -1,
				Status: -1,
			})
		} else {
			log.Infof("%s from %s", label, modelLabel)
			responses = append(responses, resp)
		}
	}

	// Generate response struct based on the responses of the individual module calls
	respmodels := models.Response{
		Body: responses,
	}

	resp, err := xml.Marshal(respmodels)
	if err != nil {
		log.Errorf("response to %s does not marshal: %s", modelLabel, logsafe.Error(err))

		return c.XML(http.StatusInternalServerError, models.Response{
			Fault:  -1,
			Status: -1,
		})
	}

	// Compress response if needed
	/*
		if v, ok := req.Header["X-Compress"]; ok {

			if len(v) > 0 && v[0] == "lz77" {
				compressed, err := lzss.Compress(resp)
				if err != nil {
					panic(err)
				}

				resp = compressed

				c.Response().Header().Set("X-Compress", v[0])
			} else {
				panic(fmt.Sprintf("unknown compression: %s", v[0]))
			}
		}
	*/

	respString, _, err := transform.String(validEncoding.NewEncoder(), string(resp))
	if err != nil {
		log.Errorf("response to %s does not encode in the request's encoding: %s", modelLabel, logsafe.Error(err))

		return c.XML(http.StatusInternalServerError, models.Response{
			Fault:  -1,
			Status: -1,
		})
	}

	resp = []byte(respString)

	// Encrypt response if needed: answered in kind, with the request's key.
	if key != "" {
		if err := arc4.XORKeyStream(key, resp); err != nil {
			return reject(c, http.StatusBadRequest, "X-Eamuse-Info key unusable")
		}

		c.Response().Header().Set("X-Eamuse-Info", req.Header.Get("X-Eamuse-Info"))
	}

	ok = true
	return c.Blob(http.StatusOK, "application/octet-stream", resp)
}

func NewServicesManager(config config.Config) ServicesManager {
	return NewServicesManagerWithObserver(config, nil)
}

// NewServicesManagerWithObserver is NewServicesManager with an observer told of each request; nil for none.
func NewServicesManagerWithObserver(config config.Config, observer RequestObserver) ServicesManager {
	return &servicesManager{
		serviceMap:          map[string]Service{},
		moduleMapsByService: map[string]ModuleMap{},
		serviceMapKeyLookup: map[string]string{},
		advertised:          config.Advertised(false),
		onLAN:               config.Advertised(true),
		observer:            observer,
	}
}
