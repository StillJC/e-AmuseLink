package services_manager

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/utils/arc4"
)

type testReply struct {
	XMLName xml.Name `xml:"echo"`
	Value   string   `xml:"value,attr"`
}

type testModule struct{}

func (testModule) Name() string { return "echo" }
func (testModule) Url() *string { return nil }
func (testModule) Dispatch(elm models.MethodXmlElement) (any, error) {
	return testReply{Value: elm.Element.SelectAttrValue("value", "")}, nil
}

type testService struct{}

func (testService) AcceptsRequest(model models.ModelString) bool { return model.Model() == "TST" }
func (testService) GetModuleMap() ModuleMap                      { return ModuleMap{"echo": testModule{}} }

func newTestManager(cfg config.Config) ServicesManager {
	m := NewServicesManager(cfg)
	m.RegisterService("TST:*:*:*", testService{})
	return m
}

func post(t *testing.T, m ServicesManager, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	if err := m.Handler(e.NewContext(req, rec)); err != nil {
		t.Fatalf("handler returned %v", err)
	}
	return rec
}

const goodCall = `<?xml version="1.0"?><call model="TST:J:A:A:2004000000" srcid="0000000000000000"><echo method="get" value="ok"/></call>`

func TestPlainRequest(t *testing.T) {
	rec := post(t, newTestManager(config.Config{}), []byte(goodCall), nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<echo value="ok"></echo>`) {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Eamuse-Info") != "" {
		t.Fatal("a plain request got an encrypted answer")
	}
}

func TestEncryptedRequestAnsweredInKind(t *testing.T) {
	const info = "1-0123abcd-ef01"
	body := []byte(goodCall)
	if err := arc4.XORKeyStream("0123abcdef01", body); err != nil {
		t.Fatal(err)
	}
	rec := post(t, newTestManager(config.Config{}), body, map[string]string{"X-Eamuse-Info": info})
	if rec.Code != http.StatusOK || rec.Header().Get("X-Eamuse-Info") != info {
		t.Fatalf("got %d, header %q", rec.Code, rec.Header().Get("X-Eamuse-Info"))
	}
	answer := rec.Body.Bytes()
	if err := arc4.XORKeyStream("0123abcdef01", answer); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(answer), `<echo value="ok"></echo>`) {
		t.Fatalf("decrypted answer %q", answer)
	}
}

func TestRejectedRequests(t *testing.T) {
	m := newTestManager(config.Config{})
	cases := []struct {
		name    string
		body    string
		headers map[string]string
		status  int
	}{
		{"too large", strings.Repeat(" ", maxRequestBytes+1), nil, http.StatusRequestEntityTooLarge},
		{"info too short", goodCall, map[string]string{"X-Eamuse-Info": "1-0123"}, http.StatusBadRequest},
		{"info not hex", goodCall, map[string]string{"X-Eamuse-Info": "1-0123abcz-ef01"}, http.StatusBadRequest},
		{"unknown compression", goodCall, map[string]string{"X-Compress": "gzip"}, http.StatusBadRequest},
		{"not xml", "<call", nil, http.StatusBadRequest},
		{"no call", `<?xml version="1.0"?><other/>`, nil, http.StatusBadRequest},
		{"no srcid", `<call model="TST:J:A:A"><echo/></call>`, nil, http.StatusBadRequest},
		{"no model", `<call srcid="1"><echo/></call>`, nil, http.StatusBadRequest},
		{"short model", `<call model="TST:J" srcid="1"><echo/></call>`, nil, http.StatusBadRequest},
		{"lz77 too large", "\x00\x00\x00", map[string]string{"X-Compress": "lz77"}, http.StatusBadRequest},
	}
	for _, c := range cases {
		body := []byte(c.body)
		if c.name == "lz77 too large" {
			// One literal, then 18-byte back-references repeating it past the limit: 8 items to a flag byte.
			body = []byte{0x01, '<'}
			for item := 1; item*18 <= 2*maxDecompressedBytes; item++ {
				if item%8 == 0 {
					body = append(body, 0x00)
				}
				body = append(body, 0x00, 0x1f)
			}
		}
		rec := post(t, m, body, c.headers)
		if rec.Code != c.status {
			t.Errorf("%s: got %d, want %d", c.name, rec.Code, c.status)
		}
	}
}

func TestCompressNoneIsPlain(t *testing.T) {
	rec := post(t, newTestManager(config.Config{}), []byte(goodCall), map[string]string{"X-Compress": "none"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestConcurrentLookups(t *testing.T) {
	m := newTestManager(config.Config{})
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			model := models.ModelString("TST:J:A:" + string(rune('A'+i%26)) + ":2004000000")
			if m.GetRegisteredServiceModules(model) == nil {
				t.Error("no modules")
			}
		}()
	}
	wg.Wait()
}

func TestKeepaliveOverride(t *testing.T) {
	var cfg config.Config
	cfg.Server.ServicesUrl = "192.168.50.1"
	cfg.Server.Keepalive = "pa=133.221.3.1&ga=192.168.0.1"
	m := NewServicesManager(cfg)
	constant := "pa=127.0.0.1"
	if got := m.Url(context.Background(), "x", constantModule{"keepalive", &constant}); got != cfg.Server.Keepalive {
		t.Fatalf("keepalive %q", got)
	}
	if got := m.Url(context.Background(), "x", constantModule{"ntp", &constant}); got != constant {
		t.Fatalf("other constant %q", got)
	}
	if got := m.Url(context.Background(), "x", testModule{}); got != "http://192.168.50.1/" {
		t.Fatalf("service url %q", got)
	}
}

// A game on the LAN is told addresses that work there, by how its request arrived and not by anything it says.
func TestAdvertisedByOrigin(t *testing.T) {
	cfg, err := config.Parse([]byte(strings.Replace(config.Default, `host: "127.0.0.1"`, `host: "192.168.1.20"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	m := NewServicesManager(*cfg)
	ownKeepalive := "own"
	for _, x := range []struct {
		name                      string
		ctx                       context.Context
		services, keepalive, shop string
	}{
		{"this computer", context.Background(), "http://192.168.50.1/", config.EmulatorKeepalive, "192.168.50.1"},
		{"remote client", WithClient(context.Background(), "id"), "http://192.168.50.1/", config.EmulatorKeepalive, "192.168.50.1"},
		{"LAN", WithLAN(context.Background(), "192.168.1.50"), "http://192.168.1.20:8080/",
			"pa=127.0.0.1&ga=127.0.0.1&ping=ping://127.0.0.1", "192.168.1.20"},
	} {
		got := []string{m.Url(x.ctx, "x", testModule{}), m.Url(x.ctx, "x", constantModule{"keepalive", &ownKeepalive}), m.ShopServer(x.ctx)}
		if want := []string{x.services, x.keepalive, x.shop}; strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: %q, want %q", x.name, got, want)
		}
	}
}

type constantModule struct {
	name string
	url  *string
}

func (c constantModule) Name() string { return c.name }
func (c constantModule) Url() *string { return c.url }
func (c constantModule) Dispatch(models.MethodXmlElement) (any, error) {
	return nil, nil
}

type recordingObserver struct {
	mu    sync.Mutex
	calls []string
}

func (r *recordingObserver) RequestHandled(model models.ModelString, srcid string, from Origin, call string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if from.Client != "" {
		srcid += " via " + from.Client
	}
	if from.LAN != "" {
		srcid += " from " + from.LAN
	}
	r.calls = append(r.calls, fmt.Sprintf("%s %s %s %v", model.Model(), srcid, call, ok))
}

func TestObserverSeesParsedRequestsOnly(t *testing.T) {
	obs := &recordingObserver{}
	m := NewServicesManagerWithObserver(config.Config{}, obs)
	m.RegisterService("TST:*:*:*", testService{})

	post(t, m, []byte(goodCall), nil)
	// No service accepts model ZZZ, so its call fails.
	post(t, m, []byte(`<call model="ZZZ:J:A:A:2004000000" srcid="0000000000000001"><nope method="x"/></call>`), nil)
	post(t, m, []byte(`not xml`), nil)

	want := []string{"TST 0000000000000000 echo.get true", "ZZZ 0000000000000001 unrecognized module.unrecognized method false"}
	if strings.Join(obs.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("observer saw %q, want %q", obs.calls, want)
	}
}

// Games send most calls under a tag no module is registered under (gamedata); the call is labelled by the module that
// took it, a name from the server's own module map, not by the tag the request used.
func TestCallTakenByAnotherModuleIsLabelledByIt(t *testing.T) {
	obs := &recordingObserver{}
	m := NewServicesManagerWithObserver(config.Config{}, obs)
	m.RegisterService("TST:*:*:*", testService{})

	post(t, m, []byte(`<call model="TST:J:A:A:2004000000" srcid="0000000000000000"><gamedata method="get" value="ok"/></call>`), nil)
	post(t, m, []byte(`<call model="TST:J:A:A:2004000000" srcid="0000000000000000"><playername method="get"/></call>`), nil)

	want := []string{"TST 0000000000000000 echo.get true", "TST 0000000000000000 echo.get true"}
	if strings.Join(obs.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("observer saw %q, want %q", obs.calls, want)
	}
}

// failingModule has one call, which fails, as a registration does when its write is refused.
type failingModule struct{}

func (failingModule) Name() string { return "local" }
func (failingModule) Url() *string { return nil }
func (failingModule) Dispatch(elm models.MethodXmlElement) (any, error) {
	if elm.Method == "regist" {
		return nil, fmt.Errorf("regist: couldn't register profile: refused")
	}
	return nil, fmt.Errorf("unknown call %s %s %s", elm.Model, elm.Module, elm.Method)
}

// otherModule has no calls of its own under gamedata, like every real module but the game's local one.
type otherModule struct{}

func (otherModule) Name() string { return "other" }
func (otherModule) Url() *string { return nil }
func (otherModule) Dispatch(elm models.MethodXmlElement) (any, error) {
	return nil, fmt.Errorf("unknown call %s %s %s", elm.Model, elm.Module, elm.Method)
}

type failingService struct{}

func (failingService) AcceptsRequest(model models.ModelString) bool { return model.Model() == "TSF" }
func (failingService) GetModuleMap() ModuleMap {
	return ModuleMap{"other": otherModule{}, "keepalive": nil, "local": failingModule{}}
}

// A call that a module has but fails, sent under a tag no module is registered under, is answered as a failure and
// recorded as that module's call, not as an unknown one.
func TestFailedCallIsReportedAsItsModules(t *testing.T) {
	obs := &recordingObserver{}
	m := NewServicesManagerWithObserver(config.Config{}, obs)
	m.RegisterService("TSF:*:*:*", failingService{})
	for i := 0; i < 20; i++ { // module order varies between runs
		rec := post(t, m, []byte(`<call model="TSF:J:A:A:2004000000" srcid="0000000000000000"><gamedata method="regist"/></call>`), nil)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `fault="-1"`) {
			t.Fatalf("failed call answered %d %s", rec.Code, rec.Body.String())
		}
	}
	for _, c := range obs.calls {
		if c != "TSF 0000000000000000 local.regist false" {
			t.Fatalf("observer saw %q", c)
		}
	}
}

// A method no module has is still an unknown call: answered as a failure, and labelled without the request's own
// module or method names.
func TestUnknownCallStaysUnknown(t *testing.T) {
	obs := &recordingObserver{}
	m := NewServicesManagerWithObserver(config.Config{}, obs)
	m.RegisterService("TSF:*:*:*", failingService{})
	rec := post(t, m, []byte(`<call model="TSF:J:A:A:2004000000" srcid="0000000000000000"><gamedata method="secretname"/></call>`), nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `fault="-1"`) {
		t.Fatalf("unknown call answered %d %s", rec.Code, rec.Body.String())
	}
	if len(obs.calls) != 1 || obs.calls[0] != "TSF 0000000000000000 unrecognized module.unrecognized method false" {
		t.Fatalf("observer saw %q", obs.calls)
	}
}
