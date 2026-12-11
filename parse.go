package main

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Kind int

const (
	KNone        Kind = iota // a timestamped line with nothing of interest; still advances the clock
	KSpawn                   // "Got character ZDOID from <name> : <peer>:<n>" with peer != 0
	KDeath                   // "Got character ZDOID from <name> : 0:0"
	KLeave                   // "Destroying abandoned non persistent zdo <x>:<y> owner <peer>"
	KConnections             // " Connections <n> ZDOS:..." (every 10 minutes)
	KStarted                 // "Session ... registered with join code <code>"
	KQuit                    // "Game - OnApplicationQuit"
)

type Event struct {
	T    time.Time
	Kind Kind
	Name string
	Peer string
	N    int
	Code string
}

var (
	tsRe    = regexp.MustCompile(`(\d\d/\d\d/\d{4} \d\d:\d\d:\d\d): (.*)$`)
	charRe  = regexp.MustCompile(`^Got character ZDOID from (.+) : (-?\d+):(\d+)\s*$`)
	leaveRe = regexp.MustCompile(`^Destroying abandoned non persistent zdo -?\d+:\d+ owner (-?\d+)\s*$`)
	connRe  = regexp.MustCompile(`^\s*Connections (\d+) ZDOS:`)
	startRe = regexp.MustCompile(`registered with join code (\d+)`)
)

// Parse extracts an event from one Valheim log line, as it appears in
// `docker logs` or in a syslog packet. ok is false when the line carries no
// Valheim timestamp. Times are read in loc (the server's TZ).
func Parse(line string, loc *time.Location) (ev Event, ok bool) {
	// valheim-logfilter echoes matched lines inside its own "Running hook" lines.
	if strings.Contains(line, "Running hook") {
		return Event{}, false
	}
	m := tsRe.FindStringSubmatch(strings.TrimRight(line, "\r\n\x00"))
	if m == nil {
		return Event{}, false
	}
	t, err := time.ParseInLocation("01/02/2006 15:04:05", m[1], loc)
	if err != nil {
		return Event{}, false
	}
	ev = Event{T: t}
	msg := m[2]
	switch {
	case strings.HasPrefix(msg, "Got character ZDOID"):
		if c := charRe.FindStringSubmatch(msg); c != nil {
			ev.Name = c[1]
			if c[2] == "0" {
				ev.Kind = KDeath
			} else {
				ev.Kind, ev.Peer = KSpawn, c[2]
			}
		}
	case strings.HasPrefix(msg, "Destroying abandoned"):
		if c := leaveRe.FindStringSubmatch(msg); c != nil {
			ev.Kind, ev.Peer = KLeave, c[1]
		}
	case strings.Contains(msg, "Connections"):
		if c := connRe.FindStringSubmatch(msg); c != nil {
			ev.Kind = KConnections
			ev.N, _ = strconv.Atoi(c[1])
		}
	case strings.Contains(msg, "registered with join code"):
		if c := startRe.FindStringSubmatch(msg); c != nil {
			ev.Kind, ev.Code = KStarted, c[1]
		}
	case strings.HasPrefix(msg, "Game - OnApplicationQuit"):
		ev.Kind = KQuit
	}
	return ev, true
}
