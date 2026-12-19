package app

import (
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/logsafe"
	"github.com/StillJC/e-AmuseLink/internal/models"
)

// Cabinet is a cabinet recently seen in requests. Model and SourceID are what the cabinet sent: the original protocol
// authenticates neither, so two cabinets reporting the same source ID are one entry, and seeing a cabinet says
// nothing about whether it is still connected.
//
// Only values in their protocol form are kept, so a request cannot make the tracker hold arbitrary text: Model is
// the first four fields of the model string when they have the form of one (see logsafe.Model), and SourceID is
// kept only when it is a PCBID as the games make it, 20 upper-case hex digits ("0140", the family byte, six serial
// bytes and the check byte). Requests with any other source ID count toward one entry per model with SourceID "".
//
// Client is the remote client credential the cabinet's requests came with, "" for this computer. It says which
// authorized client sent them, not which cabinet: one client can serve several cabinets, and the same reported
// cabinet seen through two clients is two entries.
type Cabinet struct {
	Client    string
	Model     string
	SourceID  string
	FirstSeen time.Time
	LastSeen  time.Time
	LastCall  string
	Requests  uint64
	Failures  uint64
}

var pcbid = regexp.MustCompile(`^[0-9A-F]{20}$`)

// At most this many cabinets are remembered; the one seen longest ago is forgotten first. Nothing is stored on disk.
const maxCabinets = 64

type cabinetTracker struct {
	mu       sync.Mutex
	cabinets map[string]*Cabinet
	requests atomic.Uint64
	failures atomic.Uint64
	now      func() time.Time
}

func newCabinetTracker() *cabinetTracker {
	return &cabinetTracker{cabinets: map[string]*Cabinet{}, now: time.Now}
}

func (t *cabinetTracker) RequestHandled(model models.ModelString, srcid string, client string, call string, ok bool) {
	t.requests.Add(1)
	if !ok {
		t.failures.Add(1)
	}

	now := t.now()
	modelLabel := logsafe.Model(string(model))
	if !pcbid.MatchString(srcid) {
		srcid = ""
	}
	key := client + "\x00" + modelLabel + "\x00" + srcid

	t.mu.Lock()
	defer t.mu.Unlock()

	c, found := t.cabinets[key]
	if !found {
		if len(t.cabinets) >= maxCabinets {
			var oldest string
			for k, v := range t.cabinets {
				if oldest == "" || v.LastSeen.Before(t.cabinets[oldest].LastSeen) {
					oldest = k
				}
			}
			delete(t.cabinets, oldest)
		}
		c = &Cabinet{Client: client, Model: modelLabel, SourceID: srcid, FirstSeen: now}
		t.cabinets[key] = c
	}
	c.LastSeen = now
	c.LastCall = call
	c.Requests++
	if !ok {
		c.Failures++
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
