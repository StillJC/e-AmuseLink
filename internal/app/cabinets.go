package app

import (
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/logsafe"
	"github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/internal/remote"
	"github.com/StillJC/e-AmuseLink/internal/services_manager"
)

// Cabinet is a cabinet recently seen in requests. Model and SourceID are what the cabinet sent: the original protocol
// authenticates neither, so two cabinets reporting the same source ID are one entry, and seeing a cabinet says
// nothing about whether it is still connected.
//
// Active is an inference, made when Status is called: the game service runs, the cabinet sent a request since it last
// started and within the inactivity time (Status.CabinetTimeout), and the remote client it came through, if any, is
// still authorized. The protocol has no connection to watch and no message for switching off, so a cabinet switched
// off stays active until that time has passed.
//
// Only values in their protocol form are kept, so a request cannot make the tracker hold arbitrary text: Model is
// the first four fields of the model string when they have the form of one (see logsafe.Model), and SourceID is
// kept only when it is a PCBID as the games make it, 20 upper-case hex digits ("0140", the family byte, six serial
// bytes and the check byte). Requests with any other source ID count toward one entry per model with SourceID "".
//
// Client is the remote client credential the cabinet's requests came with. It says which authorized client sent them,
// not which cabinet: one client can serve several cabinets. LAN is the IP address they came from, when they were
// received on the local network's address; nothing authenticates those. Both are "" for this computer. The same
// reported cabinet seen through two clients, or from two addresses, is two entries.
type Cabinet struct {
	Client    string
	LAN       string
	Model     string
	SourceID  string
	FirstSeen time.Time
	LastSeen  time.Time
	LastCall  string
	Requests  uint64
	Failures  uint64

	// Set by Status. ClientName and ClientState are the registered name and the state (remote.Client.State) of the
	// credential Client, "" when it is not in the credentials list.
	ClientName  string
	ClientState string
	Active      bool
}

var pcbid = regexp.MustCompile(`^[0-9A-F]{20}$`)

// At most MaxCabinets are remembered, and at most MaxSourceCabinets that came the same way: from this computer,
// from one address on the LAN, or with one remote client credential. To make room, the one seen longest ago is forgotten, of the same source when that
// source is full and otherwise of all. A source sending made-up identities can therefore push out its own cabinets,
// but not on its own everyone else's. A cabinet forgotten and seen again is a new entry. Nothing is stored on disk.
const (
	MaxCabinets       = 256
	MaxSourceCabinets = 64
)

type cabinetTracker struct {
	mu       sync.Mutex
	cabinets map[string]*Cabinet
	requests atomic.Uint64
	failures atomic.Uint64
	now      func() time.Time
}

func newCabinetTracker(now func() time.Time) *cabinetTracker {
	return &cabinetTracker{cabinets: map[string]*Cabinet{}, now: now}
}

func (t *cabinetTracker) RequestHandled(model models.ModelString, srcid string, from services_manager.Origin, call string, ok bool) {
	t.requests.Add(1)
	if !ok {
		t.failures.Add(1)
	}

	modelLabel := logsafe.Model(string(model))
	if !pcbid.MatchString(srcid) {
		srcid = ""
	}
	key := from.Client + "\x00" + from.LAN + "\x00" + modelLabel + "\x00" + srcid

	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now() // holding mu, so that LastSeen never goes back

	c, found := t.cabinets[key]
	if !found {
		t.makeRoom(from)
		c = &Cabinet{Client: from.Client, LAN: from.LAN, Model: modelLabel, SourceID: srcid, FirstSeen: now}
		t.cabinets[key] = c
	}
	c.LastSeen = now
	c.LastCall = call
	c.Requests++
	if !ok {
		c.Failures++
	}
}

// makeRoom forgets a cabinet if one more from the same source would exceed a limit. Called holding mu.
func (t *cabinetTracker) makeRoom(from services_manager.Origin) {
	same := func(c *Cabinet) bool { return c.Client == from.Client && c.LAN == from.LAN }
	n := 0
	for _, c := range t.cabinets {
		if same(c) {
			n++
		}
	}
	sourceFull := n >= MaxSourceCabinets
	if !sourceFull && len(t.cabinets) < MaxCabinets {
		return
	}
	oldest := ""
	for k, c := range t.cabinets {
		if sourceFull && !same(c) {
			continue
		}
		// Of cabinets last seen at the same moment, the first by key, so that the choice never depends on map order.
		if o := t.cabinets[oldest]; o == nil || c.LastSeen.Before(o.LastSeen) || c.LastSeen.Equal(o.LastSeen) && k < oldest {
			oldest = k
		}
	}
	delete(t.cabinets, oldest)
}

// setClients sets the name and state of the remote clients cabinets came through, as the credentials list has them
// now. The list is the one the remote listener authorizes requests by; reading it here touches no file.
func setClients(cabinets []Cabinet, registry *remote.Registry, now time.Time) {
	var clients map[string]remote.Client
	for i := range cabinets {
		c := &cabinets[i]
		if c.Client == "" || registry == nil {
			continue
		}
		if clients == nil {
			clients = map[string]remote.Client{}
			for _, rc := range registry.List() {
				clients[rc.ID] = rc
			}
		}
		if rc, ok := clients[c.Client]; ok {
			c.ClientName, c.ClientState = rc.Name, rc.State(now)
		}
	}
}

// markActive sets Active in cabinets, for a game service last started at started. See Cabinet. Called after
// setClients.
func markActive(cabinets []Cabinet, running bool, started, now time.Time, timeout time.Duration) {
	for i := range cabinets {
		c := &cabinets[i]
		c.Active = running && c.SourceID != "" && !c.LastSeen.Before(started) && now.Sub(c.LastSeen) < timeout &&
			(c.Client == "" || c.ClientState == "authorized")
	}
}

// snapshot returns copies, most recently seen first.
func (t *cabinetTracker) snapshot() []Cabinet {
	t.mu.Lock()
	out := make([]Cabinet, 0, len(t.cabinets))
	for _, c := range t.cabinets {
		out = append(out, *c)
	}
	t.mu.Unlock()

	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	return out
}
