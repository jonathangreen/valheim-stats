package main

import (
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	rejoinGap    = 15 * time.Minute // a rejoin within this continues the same session
	nightGap     = 15 * time.Minute // the night ends once the server has been empty this long
	nightMinPeak = 2                // post a night summary only if at least this many were on at once

	minRatePlaytime = time.Hour // don't show deaths/hour until a player has this much tracked playtime
)

type onlinePlayer struct {
	connID int64
	peer   string
	name   string
	start  time.Time
}

// Tracker turns log events into stored facts and Discord posts. All state it
// needs to survive a restart lives in the Store; the maps here are a cache.
// Not safe for concurrent use: feed it from one goroutine.
type Tracker struct {
	st       *Store
	post     func(t time.Time, msg string)
	joinAddr string
	online   map[string]*onlinePlayer // by peer uid
	night    *Night
	lastT    time.Time // time of the last timestamped log line seen
}

func NewTracker(st *Store, post func(time.Time, string), joinAddr string) (*Tracker, error) {
	tr := &Tracker{st: st, post: post, joinAddr: joinAddr, online: map[string]*onlinePlayer{}}
	conns, err := st.OpenConnections()
	if err != nil {
		return nil, err
	}
	for _, c := range conns {
		tr.online[c.Peer] = &onlinePlayer{connID: c.ID, peer: c.Peer, name: c.Name, start: c.Start}
	}
	if tr.night, err = st.OpenNight(); err != nil {
		return nil, err
	}
	if v, ok, err := st.GetMeta("last_t"); err != nil {
		return nil, err
	} else if ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			tr.lastT = time.Unix(n, 0)
		}
	}
	return tr, nil
}

func (tr *Tracker) Handle(ev Event) error {
	if err := tr.Tick(ev.T); err != nil {
		return err
	}
	var err error
	switch ev.Kind {
	case KSpawn:
		err = tr.spawn(ev)
	case KDeath:
		err = tr.death(ev)
	case KLeave:
		if o, ok := tr.online[ev.Peer]; ok {
			err = tr.playerLeft(o, ev.T, "leave", "")
		}
	case KConnections:
		err = tr.connections(ev)
	case KStarted:
		err = tr.started(ev)
	case KQuit:
		err = tr.closeAll(ev.T, "shutdown")
	}
	if ev.T.After(tr.lastT) {
		tr.lastT = ev.T
		if ev.Kind != KNone {
			if e := tr.st.SetMeta("last_t", strconv.FormatInt(ev.T.Unix(), 10)); err == nil {
				err = e
			}
		}
	}
	return err
}

// Tick ends the night once the server has been empty for nightGap.
func (tr *Tracker) Tick(now time.Time) error {
	n := tr.night
	if n == nil || n.EmptySince.IsZero() || len(tr.online) > 0 || now.Sub(n.EmptySince) < nightGap {
		return nil
	}
	n.End = n.EmptySince
	if err := tr.st.SaveNight(n); err != nil {
		return err
	}
	tr.night = nil
	if n.Peak < nightMinPeak {
		log.Printf("night %s–%s ended, peak %d: no summary", n.Start.Format("Jan 2 15:04"), n.End.Format("15:04"), n.Peak)
		return nil
	}
	msg, err := tr.nightSummary(n)
	if err != nil {
		return err
	}
	tr.post(now, msg)
	return nil
}

func (tr *Tracker) spawn(ev Event) error {
	if _, ok := tr.online[ev.Peer]; ok {
		return nil // respawn after a death; same peer uid
	}
	lastLeave, err := tr.st.LastLeave(ev.Name)
	if err != nil {
		return err
	}
	id, err := tr.st.AddConnection(ev.Peer, ev.Name, ev.T)
	if err != nil {
		return err
	}
	tr.online[ev.Peer] = &onlinePlayer{connID: id, peer: ev.Peer, name: ev.Name, start: ev.T}
	if tr.night == nil {
		if tr.night, err = tr.st.NewNight(ev.T); err != nil {
			return err
		}
	}
	tr.night.EmptySince = time.Time{}
	if len(tr.online) > tr.night.Peak {
		tr.night.Peak = len(tr.online)
	}
	if err := tr.st.SaveNight(tr.night); err != nil {
		return err
	}
	verb := "joined the server"
	if !lastLeave.IsZero() && ev.T.Sub(lastLeave) <= rejoinGap {
		verb = "is back"
	}
	tr.post(ev.T, fmt.Sprintf("🛡️ %s %s · %s", ev.Name, verb, tr.onlineText()))
	return nil
}

func (tr *Tracker) death(ev Event) error {
	if err := tr.st.AddDeath(ev.Name, ev.T); err != nil {
		return err
	}
	n, err := tr.st.LifetimeDeaths(ev.Name)
	if err != nil {
		return err
	}
	tonight := ""
	if tr.night != nil {
		d, err := tr.st.DeathsBetween(tr.night.Start, ev.T)
		if err != nil {
			return err
		}
		tonight = fmt.Sprintf(" · %d tonight", d[ev.Name])
	}
	tr.post(ev.T, fmt.Sprintf("💀 %s died (%d %s%s)", ev.Name, n, plural(n, "time", "times"), tonight))
	return nil
}

// deathRate is tracked deaths per hour of tracked playtime (never the seed,
// which has no playtime). ok is false until there is minRatePlaytime.
func (tr *Tracker) deathRate(name string, now time.Time) (rate float64, ok bool, err error) {
	tracked, err := tr.st.TrackedDeaths(name)
	if err != nil {
		return 0, false, err
	}
	conns, err := tr.st.ConnectionsFor(name)
	if err != nil {
		return 0, false, err
	}
	var played time.Duration
	for _, s := range mergeSessions(conns, now, rejoinGap) {
		played += s.Played
	}
	if played < minRatePlaytime {
		return 0, false, nil
	}
	return float64(tracked) / played.Hours(), true, nil
}

func (tr *Tracker) connections(ev Event) error {
	tracked := len(tr.online)
	switch {
	case ev.N == 0 && tracked > 0:
		// Missed leave lines: everyone we think is online is gone.
		log.Printf("server reports 0 connections but %d tracked online; closing them as lost", tracked)
		for _, o := range tr.sortedOnline() {
			if err := tr.playerLeft(o, ev.T, "lost", " (connection lost)"); err != nil {
				return err
			}
		}
	case ev.N < tracked:
		log.Printf("warning: server reports %d connections, %d tracked online", ev.N, tracked)
	}
	// ev.N > tracked is normal: someone is connected but still loading in.
	return nil
}

func (tr *Tracker) started(ev Event) error {
	// The server went down (crash or restart) since lastT; nobody survived it.
	if err := tr.closeAll(tr.lastT, "restart"); err != nil {
		return err
	}
	msg := "⚔️ Praise Odin! The server is up.\nJoin code: **" + ev.Code + "**"
	if tr.joinAddr != "" {
		msg += "\nJoin IP: " + tr.joinAddr
	}
	tr.post(ev.T, msg)
	return nil
}

// closeAll ends every open connection at t without posting (the server is
// going down; the restart/shutdown hooks already say so).
func (tr *Tracker) closeAll(t time.Time, reason string) error {
	if len(tr.online) == 0 {
		return nil
	}
	for _, o := range tr.sortedOnline() {
		if err := tr.closeOne(o, t, reason); err != nil {
			return err
		}
	}
	if tr.night != nil && tr.night.EmptySince.IsZero() {
		tr.night.EmptySince = t
		return tr.st.SaveNight(tr.night)
	}
	return nil
}

func (tr *Tracker) closeOne(o *onlinePlayer, t time.Time, reason string) error {
	if t.Before(o.start) {
		t = o.start
	}
	if err := tr.st.CloseConnection(o.connID, t, reason); err != nil {
		return err
	}
	delete(tr.online, o.peer)
	return nil
}

func (tr *Tracker) playerLeft(o *onlinePlayer, t time.Time, reason, note string) error {
	if err := tr.closeOne(o, t, reason); err != nil {
		return err
	}
	conns, err := tr.st.ConnectionsFor(o.name)
	if err != nil {
		return err
	}
	var played time.Duration
	if s := mergeSessions(conns, t, rejoinGap); len(s) > 0 {
		played = s[len(s)-1].Played
	}
	tr.post(t, fmt.Sprintf("👋 %s left after %s%s · %s", o.name, fmtDur(played), note, tr.onlineText()))
	if len(tr.online) == 0 && tr.night != nil {
		tr.night.EmptySince = t
		return tr.st.SaveNight(tr.night)
	}
	return nil
}

// nightSummary is a headline plus a table (in a code block so the columns
// line up in Discord) of everyone who played tonight.
func (tr *Tracker) nightSummary(n *Night) (string, error) {
	deaths, err := tr.st.DeathsBetween(n.Start, n.End)
	if err != nil {
		return "", err
	}
	players, err := tr.st.PlayersBetween(n.Start, n.End)
	if err != nil {
		return "", err
	}
	type row struct {
		name           string
		tonight, total int
		rate           string
	}
	var rows []row
	total, top, width := 0, 0, len("Player")
	for _, name := range players {
		r := row{name: name, tonight: deaths[name], rate: "-"}
		if r.total, err = tr.st.LifetimeDeaths(name); err != nil {
			return "", err
		}
		if rate, ok, err := tr.deathRate(name, n.End); err != nil {
			return "", err
		} else if ok {
			r.rate = fmt.Sprintf("%.1f", rate)
		}
		rows = append(rows, r)
		total += r.tonight
		top = max(top, r.tonight)
		width = max(width, len([]rune(name)))
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].tonight != rows[j].tonight {
			return rows[i].tonight > rows[j].tonight
		}
		return rows[i].total > rows[j].total
	})

	var b strings.Builder
	fmt.Fprintf(&b, "🌙 That's a wrap! %s · %d players · %d %s", fmtDur(n.End.Sub(n.Start)), len(players), total, plural(total, "death", "deaths"))
	if total == 0 {
		b.WriteString("\nNot a single death tonight! 🎉")
	} else {
		var leaders []string
		for _, r := range rows {
			if r.tonight == top {
				leaders = append(leaders, r.name)
			}
		}
		each := ""
		if len(leaders) > 1 {
			each = " each"
		}
		fmt.Fprintf(&b, "\nMost deaths: %s (%d%s) 💀", joinNames(leaders), top, each)
	}
	fmt.Fprintf(&b, "\n```\n%-*s  Tonight  Total  Per hr\n", width, "Player")
	for _, r := range rows {
		pad := width - len([]rune(r.name))
		fmt.Fprintf(&b, "%s%s  %7d  %5d  %6s\n", r.name, strings.Repeat(" ", pad), r.tonight, r.total, r.rate)
	}
	b.WriteString("```")
	return b.String(), nil
}

func (tr *Tracker) sortedOnline() []*onlinePlayer {
	out := make([]*onlinePlayer, 0, len(tr.online))
	for _, o := range tr.online {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start.Before(out[j].start) })
	return out
}

func (tr *Tracker) onlineText() string {
	switch n := len(tr.online); n {
	case 0:
		return "the server is empty"
	case 1:
		return "1 player online"
	default:
		return fmt.Sprintf("%d players online", n)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	default:
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
}

func fmtDur(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Minute {
		return "under a minute"
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}
