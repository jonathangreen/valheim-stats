package main

import (
	"database/sql"
	"sort"
	"time"

	_ "modernc.org/sqlite"
)

// Everything is stored as raw facts (connections, deaths, nights) so any
// stat can be recomputed later, e.g. with a different session-merge gap.
const schema = `
CREATE TABLE IF NOT EXISTS connections(
  id INTEGER PRIMARY KEY,
  peer TEXT NOT NULL,          -- Valheim peer uid, new for every connection
  name TEXT NOT NULL,          -- character name
  start_ts INTEGER NOT NULL,   -- unix seconds
  end_ts INTEGER,              -- NULL while online
  end_reason TEXT              -- leave | lost | restart | shutdown
);
CREATE INDEX IF NOT EXISTS connections_name ON connections(name, start_ts);
CREATE TABLE IF NOT EXISTS deaths(
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  ts INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS deaths_ts ON deaths(ts);
-- Deaths from before tracking began (from Discord history). Lifetime totals
-- only: never use these in per-session or per-hour rates.
CREATE TABLE IF NOT EXISTS death_seed(
  name TEXT PRIMARY KEY,
  deaths INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS nights(
  id INTEGER PRIMARY KEY,
  start_ts INTEGER NOT NULL,
  end_ts INTEGER,              -- NULL while the night is open
  empty_since INTEGER,         -- set while the server is empty
  peak INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS meta(
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
`

type Store struct{ db *sql.DB }

type Conn struct {
	ID     int64
	Peer   string
	Name   string
	Start  time.Time
	End    time.Time // zero while online
	Reason string
}

type Night struct {
	ID         int64
	Start      time.Time
	End        time.Time
	EmptySince time.Time
	Peak       int
}

func OpenStore(path string) (*Store, error) {
	dsn := path
	if path != ":memory:" {
		dsn = "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; also keeps :memory: a single database
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func unix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

func fromUnix(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return time.Unix(n.Int64, 0)
}

func (s *Store) AddConnection(peer, name string, start time.Time) (int64, error) {
	r, err := s.db.Exec(`INSERT INTO connections(peer, name, start_ts) VALUES(?, ?, ?)`, peer, name, start.Unix())
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *Store) CloseConnection(id int64, end time.Time, reason string) error {
	_, err := s.db.Exec(`UPDATE connections SET end_ts = ?, end_reason = ? WHERE id = ?`, end.Unix(), reason, id)
	return err
}

func (s *Store) queryConns(where string, args ...any) ([]Conn, error) {
	rows, err := s.db.Query(`SELECT id, peer, name, start_ts, end_ts, COALESCE(end_reason, '') FROM connections `+where+` ORDER BY start_ts, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conn
	for rows.Next() {
		var c Conn
		var start int64
		var end sql.NullInt64
		if err := rows.Scan(&c.ID, &c.Peer, &c.Name, &start, &end, &c.Reason); err != nil {
			return nil, err
		}
		c.Start, c.End = time.Unix(start, 0), fromUnix(end)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) OpenConnections() ([]Conn, error) { return s.queryConns(`WHERE end_ts IS NULL`) }

func (s *Store) ConnectionsFor(name string) ([]Conn, error) {
	return s.queryConns(`WHERE name = ?`, name)
}

// LastLeave is when name's most recent finished connection ended.
func (s *Store) LastLeave(name string) (time.Time, error) {
	var end sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(end_ts) FROM connections WHERE name = ?`, name).Scan(&end)
	return fromUnix(end), err
}

func (s *Store) AddDeath(name string, t time.Time) error {
	_, err := s.db.Exec(`INSERT INTO deaths(name, ts) VALUES(?, ?)`, name, t.Unix())
	return err
}

func (s *Store) LifetimeDeaths(name string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COALESCE((SELECT deaths FROM death_seed WHERE name = ?), 0)
	                           + (SELECT COUNT(*) FROM deaths WHERE name = ?)`, name, name).Scan(&n)
	return n, err
}

func (s *Store) TrackedDeaths(name string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM deaths WHERE name = ?`, name).Scan(&n)
	return n, err
}

func (s *Store) DeathsBetween(a, b time.Time) (map[string]int, error) {
	rows, err := s.db.Query(`SELECT name, COUNT(*) FROM deaths WHERE ts >= ? AND ts <= ? GROUP BY name`, a.Unix(), b.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, rows.Err()
}

// PlayersBetween lists everyone connected at some point in [a, b].
func (s *Store) PlayersBetween(a, b time.Time) ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT name FROM connections
	                         WHERE start_ts <= ? AND (end_ts IS NULL OR end_ts >= ?) ORDER BY name`, b.Unix(), a.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func (s *Store) OpenNight() (*Night, error) {
	var n Night
	var start int64
	var end, empty sql.NullInt64
	err := s.db.QueryRow(`SELECT id, start_ts, end_ts, empty_since, peak FROM nights
	                      WHERE end_ts IS NULL ORDER BY id DESC LIMIT 1`).Scan(&n.ID, &start, &end, &empty, &n.Peak)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	n.Start, n.End, n.EmptySince = time.Unix(start, 0), fromUnix(end), fromUnix(empty)
	return &n, nil
}

func (s *Store) NewNight(start time.Time) (*Night, error) {
	r, err := s.db.Exec(`INSERT INTO nights(start_ts) VALUES(?)`, start.Unix())
	if err != nil {
		return nil, err
	}
	id, err := r.LastInsertId()
	return &Night{ID: id, Start: start}, err
}

func (s *Store) SaveNight(n *Night) error {
	_, err := s.db.Exec(`UPDATE nights SET end_ts = ?, empty_since = ?, peak = ? WHERE id = ?`,
		unix(n.End), unix(n.EmptySince), n.Peak, n.ID)
	return err
}

func (s *Store) GetMeta(key string) (string, bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return v, err == nil, err
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key, value) VALUES(?, ?)
	                     ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (s *Store) SetSeed(name string, deaths int) error {
	_, err := s.db.Exec(`INSERT INTO death_seed(name, deaths) VALUES(?, ?)
	                     ON CONFLICT(name) DO UPDATE SET deaths = excluded.deaths`, name, deaths)
	return err
}

type PlayerStats struct {
	Name     string
	Lifetime int           // seed + tracked
	Tracked  int           // deaths seen by this program (have playtime to go with them)
	Sessions int           // connections merged with rejoinGap
	Played   time.Duration // total time in game
}

func (s *Store) Report(now time.Time) ([]PlayerStats, error) {
	rows, err := s.db.Query(`SELECT name FROM connections UNION SELECT name FROM deaths UNION SELECT name FROM death_seed`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []PlayerStats
	for _, name := range names {
		ps := PlayerStats{Name: name}
		if ps.Lifetime, err = s.LifetimeDeaths(name); err != nil {
			return nil, err
		}
		if ps.Tracked, err = s.TrackedDeaths(name); err != nil {
			return nil, err
		}
		conns, err := s.ConnectionsFor(name)
		if err != nil {
			return nil, err
		}
		sessions := mergeSessions(conns, now, rejoinGap)
		ps.Sessions = len(sessions)
		for _, se := range sessions {
			ps.Played += se.Played
		}
		out = append(out, ps)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Lifetime > out[j].Lifetime })
	return out, nil
}

type Session struct {
	Start, End time.Time
	Played     time.Duration // connected time; gaps between merged connections don't count
}

// mergeSessions joins one player's connections (sorted by start) into
// sessions: a reconnect within gap of the last leave continues the session.
// Open connections are counted up to now.
func mergeSessions(conns []Conn, now time.Time, gap time.Duration) []Session {
	var out []Session
	for _, c := range conns {
		end := c.End
		if end.IsZero() {
			end = now
		}
		if end.Before(c.Start) {
			end = c.Start
		}
		played := end.Sub(c.Start)
		if n := len(out); n > 0 && c.Start.Sub(out[n-1].End) <= gap {
			if end.After(out[n-1].End) {
				out[n-1].End = end
			}
			out[n-1].Played += played
			continue
		}
		out = append(out, Session{Start: c.Start, End: end, Played: played})
	}
	return out
}
