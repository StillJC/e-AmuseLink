package services_manager

import (
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/beevik/etree"
	"github.com/labstack/echo/v4"
	"github.com/labstack/gommon/log"

	"eamold/internal/config"
	"eamold/internal/models"
	"eamold/utils/arc4"
	"eamold/utils/lzss"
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
	Url(name string, module Module) string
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
	config                  config.Config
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

func (m *servicesManager) Url(name string, module Module) string {
	// The configured keepalive replaces every service's own.
	if module.Name() == "keepalive" && m.config.Server.Keepalive != "" {
		return m.config.Server.Keepalive
	}

	urlOverride := module.Url()

	if urlOverride != nil {
		return *urlOverride
	}

	return m.config.MakeUrl("/")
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
	if modules, ok := m.getAcceptingService(elm.Model); ok {
		if callback, ok2 := modules[elm.Module]; ok2 {
			return callback.Dispatch(elm)
		}

		// Try all dispatch functions for the case where the module name provided in the XML doesn't match the service name
		for _, callback := range modules {
			if callback == nil {
				continue
			}

			r, err := callback.Dispatch(elm)
			if err == nil {
				// found match
				return r, nil
			}

			log.Printf("err: %v\n", err)
		}
	}

	return nil, fmt.Errorf("unknown call %s %s %s", elm.Model, elm.Module, elm.Method)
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

// Card PINs never reach the log files.
var secretAttribute = regexp.MustCompile(`\b((?:ir)?pass)="[^"]*"`)

func redactSecrets(xmlText string) string {
	return secretAttribute.ReplaceAllString(xmlText, `$1="*"`)
}

// A model field as a part of a file name.
var unsafeNameCharacters = regexp.MustCompile(`[^0-9A-Za-z]`)

func safeName(field string) string {
	return unsafeNameCharacters.ReplaceAllString(field, "_")
}

func reject(c echo.Context, status int, reason string) error {
	log.Warnf("rejected request from %s: %s", c.RealIP(), reason)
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
				return reject(c, http.StatusBadRequest, err.Error())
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

	curTime := time.Now()
	outputPath := ""

	// Request and response logging is a debugging aid, off unless configured, and kept to the server's own user.
	if m.config.Server.Logging {
		outputPath = filepath.Join("output", fmt.Sprintf("%s_%s_%s", safeName(modelmodels.Model()), safeName(modelmodels.Dest()), safeName(modelmodels.Spec())))
		os.MkdirAll(outputPath, 0o700)
		os.WriteFile(filepath.Join(outputPath, fmt.Sprintf("%d_request.xml", curTime.UnixNano())), []byte(redactSecrets(bodyString)), 0o600)
	}

	responses := []any{}
	for _, methodCall := range call.ChildElements() {
		elm := models.MethodXmlElement{
			Model:    modelmodels,
			SourceId: srcid,
			Module:   methodCall.Tag,
			Method:   methodCall.SelectAttrValue("method", ""),
			Element:  methodCall,
		}

		resp, err := m.Dispatch(elm)

		if err != nil {
			log.Errorf("%s.%s from %s failed: %v", elm.Module, elm.Method, model, err)

			// TODO: What's the proper way to respond with an error?
			return c.XML(http.StatusInternalServerError, models.Response{
				Fault:  -1,
				Status: -1,
			})
		} else {
			log.Infof("%s.%s from %s", elm.Module, elm.Method, model)
			responses = append(responses, resp)
		}
	}

	// Generate response struct based on the responses of the individual module calls
	respmodels := models.Response{
		Body: responses,
	}

	resp, err := xml.Marshal(respmodels)
	if err != nil {
		log.Errorf("response to %s does not marshal: %v", model, err)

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
		log.Errorf("response to %s does not encode as %v: %v", model, validEncoding, err)

		return c.XML(http.StatusInternalServerError, models.Response{
			Fault:  -1,
			Status: -1,
		})
	}

	resp = []byte(respString)

	if m.config.Server.Logging {
		os.WriteFile(filepath.Join(outputPath, fmt.Sprintf("%d_response.xml", curTime.UnixNano())), []byte(redactSecrets(string(resp))), 0o600)
	}

	// Encrypt response if needed: answered in kind, with the request's key.
	if key != "" {
		if err := arc4.XORKeyStream(key, resp); err != nil {
			return reject(c, http.StatusBadRequest, "X-Eamuse-Info key unusable")
		}

		c.Response().Header().Set("X-Eamuse-Info", req.Header.Get("X-Eamuse-Info"))
	}

	return c.Blob(http.StatusOK, "application/octet-stream", resp)
}

func NewServicesManager(config config.Config) ServicesManager {
	return &servicesManager{
		serviceMap:          map[string]Service{},
		moduleMapsByService: map[string]ModuleMap{},
		serviceMapKeyLookup: map[string]string{},
		config:              config,
	}
}
